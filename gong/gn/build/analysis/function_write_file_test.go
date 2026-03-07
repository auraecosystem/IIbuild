// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestWriteFileFunction(t *testing.T) {
	f := writeFileFunction{}

	tempDir := t.TempDir()
	
	buildDirName := "out/Debug"
	buildDirAbs := filepath.Join(tempDir, buildDirName)
	if err := os.MkdirAll(buildDirAbs, 0755); err != nil {
		t.Fatalf("failed to create build dir: %v", err)
	}

	buildSettings := &environment.BuildSettings{
		RootPath: tempDir,
	}
	buildDir, err := fs.MakeSourceDir("//" + buildDirName)
	if err != nil {
		t.Fatalf("failed to make build dir SourceDir: %v", err)
	}
	buildSettings.BuildDir = buildDir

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


	readFile := func(name string) string {
		bytes, err := os.ReadFile(filepath.Join(buildDirAbs, name))
		if err != nil {
			t.Fatalf("failed to read file %s: %v", name, err)
		}
		return string(bytes)
	}

	t.Run("default conversion string", func(t *testing.T) {
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("//" + buildDirName + "/str.txt"),
			resolve.NewOriginlessStringValue("hello world\n"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got := readFile("str.txt")
		if got != "hello world\n" {
			t.Errorf("got %q, want %q", got, "hello world\n")
		}
	})

	t.Run("default conversion list", func(t *testing.T) {
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("//" + buildDirName + "/list.txt"),
			resolve.NewOriginlessListValue([]resolve.Value{
				resolve.NewOriginlessStringValue("line 1"),
				resolve.NewOriginlessStringValue("line 2"),
			}),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got := readFile("list.txt")
		if got != "line 1\nline 2\n" {
			t.Errorf("got %q, want %q", got, "line 1\nline 2\n")
		}
	})

	t.Run("string conversion non-string", func(t *testing.T) {
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("//" + buildDirName + "/str_non.txt"),
			resolve.NewOriginlessIntegerValue(42),
			resolve.NewOriginlessStringValue("string"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got := readFile("str_non.txt")
		if got != `"42"` {
			t.Errorf("got %q, want %q", got, `"42"`)
		}
	})

	t.Run("value conversion string", func(t *testing.T) {
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("//" + buildDirName + "/val_str.txt"),
			resolve.NewOriginlessStringValue("foo"),
			resolve.NewOriginlessStringValue("value"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got := readFile("val_str.txt")
		if got != `"foo"` {
			t.Errorf("got %q, want %q", got, `"foo"`)
		}
	})

	t.Run("json conversion scope", func(t *testing.T) {
		nestedScope := scope.NewNestedScope()
		nestedScope.SetValue("a", resolve.NewOriginlessIntegerValue(1), nil)
		nestedScope.SetValue("b", resolve.NewOriginlessBooleanValue(true), nil)
		
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("//" + buildDirName + "/json_scope.txt"),
			resolve.NewScopeValue(nestedScope),
			resolve.NewOriginlessStringValue("json"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got := readFile("json_scope.txt")
		want := "{\n  \"a\": 1,\n  \"b\": true\n}"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("scope conversion", func(t *testing.T) {
		nestedScope := scope.NewNestedScope()
		nestedScope.SetValue("a", resolve.NewOriginlessIntegerValue(1), nil)
		
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("//" + buildDirName + "/scope.txt"),
			resolve.NewScopeValue(nestedScope),
			resolve.NewOriginlessStringValue("scope"),
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got := readFile("scope.txt")
		want := "  a = 1\n"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("write only if changed", func(t *testing.T) {
		filePath := "//" + buildDirName + "/changed.txt"
		sysPath := filepath.Join(buildDirAbs, "changed.txt")

		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue(filePath),
			resolve.NewOriginlessStringValue("content"),
		})
		if err != nil {
			t.Fatalf("First run failed: %v", err)
		}

		oldTime := time.Now().Add(-1 * time.Hour).Truncate(time.Second)
		if err := os.Chtimes(sysPath, oldTime, oldTime); err != nil {
			t.Fatalf("Chtimes failed: %v", err)
		}

		_, err = f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue(filePath),
			resolve.NewOriginlessStringValue("content"),
		})
		if err != nil {
			t.Fatalf("Second run failed: %v", err)
		}

		stat, err := os.Stat(sysPath)
		if err != nil {
			t.Fatalf("Stat failed: %v", err)
		}
		// Use Round or Truncate to avoid sub-second differences if any,
		// but Chtimes should be exact.
		if !stat.ModTime().Equal(oldTime) {
			t.Errorf("expected mod time to be %v, got %v (file was overwritten)", oldTime, stat.ModTime())
		}

		_, err = f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue(filePath),
			resolve.NewOriginlessStringValue("new content"),
		})
		if err != nil {
			t.Fatalf("Third run failed: %v", err)
		}

		stat, err = os.Stat(sysPath)
		if err != nil {
			t.Fatalf("Stat failed: %v", err)
		}
		if stat.ModTime().Equal(oldTime) {
			t.Error("expected mod time to be updated, but it is still the old time")
		}
	})

	t.Run("write outside output directory", func(t *testing.T) {
		_, err := f.Run(scope, &parse.FunctionCallNode{}, []resolve.Value{
			resolve.NewOriginlessStringValue("//outside.txt"),
			resolve.NewOriginlessStringValue("content"),
		})
		if err == nil {
			t.Error("expected error writing outside output directory, got nil")
		}
	})

	t.Run("wrong arg count", func(t *testing.T) {
		_, err := f.Run(scope, &parse.FunctionCallNode{
			Function: syntax.MakeToken(syntax.TokenIdentifier, "write_file"),
		}, []resolve.Value{
			resolve.NewOriginlessStringValue("file.txt"),
		})
		if err == nil {
			t.Error("expected error, got nil")
		}
	})
}
