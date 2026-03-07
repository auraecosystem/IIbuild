// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestReadFileFunction(t *testing.T) {
	f := readFileFunction{}

	tempDir := t.TempDir()
	buildSettings := &environment.BuildSettings{
		RootPath: tempDir,
	}
	srcDir, err := fs.MakeSourceDir("//")
	if err != nil {
		t.Fatalf("failed to make source dir: %v", err)
	}

	scope := resolve.NewScope(
		&scopeContext{
			settings:  NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{})),
			sourceDir: srcDir,
		},
		nil,
		nil,
	)


	writeFile := func(name, content string) {
		err := os.WriteFile(filepath.Join(tempDir, name), []byte(content), 0644)
		if err != nil {
			t.Fatalf("failed to write file %s: %v", name, err)
		}
	}

	t.Run("string format", func(t *testing.T) {
		writeFile("str.txt", "hello world\n")
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("str.txt"),
			resolve.NewOriginlessStringValue("string"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.StringValue](val)
		if err != nil {
			t.Fatalf("expected string: %v", err)
		}
		if got.RawGNString() != "hello world\n" {
			t.Errorf("got %q, want %q", got.RawGNString(), "hello world\n")
		}
	})

	t.Run("trim string format", func(t *testing.T) {
		writeFile("trim.txt", "  hello world  \n")
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("trim.txt"),
			resolve.NewOriginlessStringValue("trim string"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.StringValue](val)
		if err != nil {
			t.Fatalf("expected string: %v", err)
		}
		if got.RawGNString() != "hello world" {
			t.Errorf("got %q, want %q", got.RawGNString(), "hello world")
		}
	})

	t.Run("list lines format", func(t *testing.T) {
		writeFile("lines.txt", "  line 1  \n  line 2  \n")
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("lines.txt"),
			resolve.NewOriginlessStringValue("list lines"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.ListValue](val)
		if err != nil {
			t.Fatalf("expected list: %v", err)
		}
		var gotLines []string
		for item := range got.Values() {
			strVal, err := resolve.AsValue[*resolve.StringValue](item)
			if err != nil {
				t.Fatalf("expected string in list: %v", err)
			}
			gotLines = append(gotLines, strVal.RawGNString())
		}
		wantLines := []string{"line 1", "line 2"}
		if len(gotLines) != len(wantLines) {
			t.Fatalf("got %d lines, want %d", len(gotLines), len(wantLines))
		}
		for i := range wantLines {
			if gotLines[i] != wantLines[i] {
				t.Errorf("line %d: got %q, want %q", i, gotLines[i], wantLines[i])
			}
		}
	})

	t.Run("value format", func(t *testing.T) {
		writeFile("val.txt", "42")
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("val.txt"),
			resolve.NewOriginlessStringValue("value"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.IntegerValue](val)
		if err != nil {
			t.Fatalf("expected integer: %v", err)
		}
		if got.Value() != 42 {
			t.Errorf("got %d, want 42", got.Value())
		}
	})

	t.Run("value format empty", func(t *testing.T) {
		writeFile("empty_val.txt", "")
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("empty_val.txt"),
			resolve.NewOriginlessStringValue("value"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if val != nil {
			t.Errorf("expected nil (None) value, got %v", val)
		}
	})

	t.Run("json format", func(t *testing.T) {
		writeFile("json.txt", `{"a": 1, "b": true, "c": "str", "d": [1, 2], "e": {}}`)
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("json.txt"),
			resolve.NewOriginlessStringValue("json"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.ScopeValue](val)
		if err != nil {
			t.Fatalf("expected scope: %v", err)
		}
		s := got.Scope()
		
		// Check a
		a := s.Value("a", false)
		aInt, err := resolve.AsValue[*resolve.IntegerValue](a)
		if err != nil || aInt.Value() != 1 {
			t.Errorf("invalid a: %v", a)
		}
		
		// Check b
		b := s.Value("b", false)
		bBool, err := resolve.AsValue[*resolve.BooleanValue](b)
		if err != nil || !bBool.Value() {
			t.Errorf("invalid b: %v", b)
		}

		// Check c
		c := s.Value("c", false)
		cStr, err := resolve.AsValue[*resolve.StringValue](c)
		if err != nil || cStr.RawGNString() != "str" {
			t.Errorf("invalid c: %v", c)
		}

		// Check d
		d := s.Value("d", false)
		dList, err := resolve.AsValue[*resolve.ListValue](d)
		if err != nil {
			t.Fatalf("invalid d: %v", d)
		}
		var gotD []int64
		for item := range dList.Values() {
			intVal, err := resolve.AsValue[*resolve.IntegerValue](item)
			if err != nil {
				t.Fatalf("expected integer in list: %v", err)
			}
			gotD = append(gotD, intVal.Value())
		}
		if len(gotD) != 2 || gotD[0] != 1 || gotD[1] != 2 {
			t.Errorf("got d = %v, want [1, 2]", gotD)
		}
	})

	t.Run("json format float error", func(t *testing.T) {
		writeFile("json_float.txt", `{"a": 1.2}`)
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("json_float.txt"),
			resolve.NewOriginlessStringValue("json"),
		})
		if err == nil {
			t.Error("expected error for float in JSON, got nil")
		}
	})

	t.Run("json format invalid identifier error", func(t *testing.T) {
		writeFile("json_invalid_id.txt", `{"1a": 1}`)
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("json_invalid_id.txt"),
			resolve.NewOriginlessStringValue("json"),
		})
		if err == nil {
			t.Error("expected error for invalid identifier in JSON key, got nil")
		}
	})

	t.Run("json format null error", func(t *testing.T) {
		writeFile("json_null.txt", `{"a": null}`)
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("json_null.txt"),
			resolve.NewOriginlessStringValue("json"),
		})
		if err == nil {
			t.Error("expected error for null in JSON, got nil")
		}
	})

	t.Run("trim json format", func(t *testing.T) {
		writeFile("trim_json.txt", `   {"a": 1}   `)
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("trim_json.txt"),
			resolve.NewOriginlessStringValue("trim json"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.ScopeValue](val)
		if err != nil {
			t.Fatalf("expected scope: %v", err)
		}
		s := got.Scope()
		a := s.Value("a", false)
		aInt, err := resolve.AsValue[*resolve.IntegerValue](a)
		if err != nil || aInt.Value() != 1 {
			t.Errorf("invalid a: %v", a)
		}
	})


	t.Run("scope format", func(t *testing.T) {
		writeFile("scope.txt", "a = 1\nb = true\n")
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("scope.txt"),
			resolve.NewOriginlessStringValue("scope"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.ScopeValue](val)
		if err != nil {
			t.Fatalf("expected scope: %v", err)
		}
		s := got.Scope()
		a := s.Value("a", false)
		aInt, err := resolve.AsValue[*resolve.IntegerValue](a)
		if err != nil || aInt.Value() != 1 {
			t.Errorf("invalid a: %v", a)
		}
	})

	t.Run("discard format", func(t *testing.T) {
		writeFile("discard.txt", "some content")
		val, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("discard.txt"),
			resolve.NewOriginlessStringValue(""),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if val != nil {
			t.Errorf("expected nil (None) value, got %v", val)
		}
	})

	t.Run("wrong arg count", func(t *testing.T) {
		_, err := f.Run(scope, &parse.FunctionCallNode{
			Function: syntax.MakeToken(syntax.TokenIdentifier, "read_file"),
		}, []resolve.Value{
			resolve.NewOriginlessStringValue("file.txt"),
		})
		if err == nil {
			t.Error("expected error, got nil")
		}
	})
}
