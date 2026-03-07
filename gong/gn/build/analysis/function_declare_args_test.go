// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"strings"
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func parseString(t *testing.T, content string) *parse.BlockNode {
	t.Helper()
	content = strings.ReplaceAll(content, "\t", "  ")
	tokens, err := syntax.Tokenize(syntax.LiteralInput{
		CustomName: "test",
		Bytes:      []byte(content),
	})
	if err != nil {
		t.Fatalf("failed to tokenize: %v", err)
	}
	root, err := parse.Parse(tokens)
	if err != nil {
		t.Fatalf("failed to parse: %v", err)
	}
	block, ok := root.(*parse.BlockNode)
	if !ok {
		t.Fatalf("expected BlockNode, got %T", root)
	}
	return block
}

func TestDeclareArgsFunction(t *testing.T) {
	f := declareArgsFunction{}

	buildDir := mustDir(t, "//out/Debug/")
	defaultToolchain := environment.Label{
		Dir:  mustDir(t, "//toolchain/"),
		Name: "default",
	}

	t.Run("basic declaration", func(t *testing.T) {
		buildSettings := &environment.BuildSettings{
			BuildDir:         buildDir,
			DefaultToolchain: defaultToolchain,
		}
		settings := NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{}))
		settings.toolchainLabel = defaultToolchain

		scope := resolve.NewScope(
			&scopeContext{
				settings:  settings,
				sourceDir: mustDir(t, "//"),
			},
			nil,
			nil,
		)

		block := parseString(t, `
			declare_args() {
				my_arg = 10
				my_str = "hello"
			}
		`)
		callNode, ok := block.Statements[0].(*parse.FunctionCallNode)
		if !ok {
			t.Fatalf("expected FunctionCallNode, got %T", block.Statements[0])
		}

		// declare_args takes no args directly.
		args := []resolve.Value{}

		_, err := f.Run(scope, callNode, args, callNode.Block)
		if err != nil {
			t.Fatalf("Run() failed: %v", err)
		}

		// Values should be registered in baseConfig.
		gotArg := settings.baseConfig.Value("my_arg", false)
		if gotArg == nil {
			t.Fatal("my_arg was not registered in baseConfig")
		}
		if val, err := resolve.AsValue[*resolve.IntegerValue](gotArg); err != nil || val.Value() != 10 {
			t.Errorf("my_arg = %v, want 10", gotArg)
		}

		gotStr := settings.baseConfig.Value("my_str", false)
		if gotStr == nil {
			t.Fatal("my_str was not registered in baseConfig")
		}
		if val, err := resolve.AsValue[*resolve.StringValue](gotStr); err != nil || val.RawGNString() != "hello" {
			t.Errorf("my_str = %v, want hello", gotStr)
		}
	})

	t.Run("override with DefaultArgs", func(t *testing.T) {
		buildSettings := &environment.BuildSettings{
			BuildDir:         buildDir,
			DefaultToolchain: defaultToolchain,
			DefaultArgs: map[string]resolve.Value{
				"my_arg": resolve.NewOriginlessIntegerValue(42),
			},
		}
		settings := NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{}))
		settings.toolchainLabel = defaultToolchain

		scope := resolve.NewScope(
			&scopeContext{
				settings:  settings,
				sourceDir: mustDir(t, "//"),
			},
			nil,
			nil,
		)

		block := parseString(t, `
			declare_args() {
				my_arg = 10
				my_other = "default"
			}
		`)
		callNode, ok := block.Statements[0].(*parse.FunctionCallNode)
		if !ok {
			t.Fatalf("expected FunctionCallNode, got %T", block.Statements[0])
		}

		_, err := f.Run(scope, callNode, []resolve.Value{}, callNode.Block)
		if err != nil {
			t.Fatalf("Run() failed: %v", err)
		}

		// my_arg should be overridden to 42.
		gotArg := settings.baseConfig.Value("my_arg", false)
		if gotArg == nil {
			t.Fatal("my_arg was not registered in baseConfig")
		}
		if val, err := resolve.AsValue[*resolve.IntegerValue](gotArg); err != nil || val.Value() != 42 {
			t.Errorf("my_arg = %v, want 42 (overridden)", gotArg)
		}

		// my_other should remain "default".
		gotOther := settings.baseConfig.Value("my_other", false)
		if gotOther == nil {
			t.Fatal("my_other was not registered")
		}
		if val, err := resolve.AsValue[*resolve.StringValue](gotOther); err != nil || val.RawGNString() != "default" {
			t.Errorf("my_other = %v, want default", gotOther)
		}
	})

	t.Run("no override if already defined in baseConfig", func(t *testing.T) {
		buildSettings := &environment.BuildSettings{
			BuildDir:         buildDir,
			DefaultToolchain: defaultToolchain,
		}
		settings := NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{}))
		settings.toolchainLabel = defaultToolchain

		// Pre-populate my_arg in baseConfig (simulating a toolchain override, or previous declaration)
		settings.baseConfig.SetValue("my_arg", resolve.NewOriginlessIntegerValue(100), nil)

		scope := resolve.NewScope(
			&scopeContext{
				settings:  settings,
				sourceDir: mustDir(t, "//"),
			},
			nil,
			nil,
		)

		block := parseString(t, `
			declare_args() {
				my_arg = 10
			}
		`)
		callNode, ok := block.Statements[0].(*parse.FunctionCallNode)
		if !ok {
			t.Fatalf("expected FunctionCallNode, got %T", block.Statements[0])
		}

		_, err := f.Run(scope, callNode, []resolve.Value{}, callNode.Block)
		if err != nil {
			t.Fatalf("Run() failed: %v", err)
		}

		// my_arg should NOT be overwritten by the default value.
		gotArg := settings.baseConfig.Value("my_arg", false)
		if gotArg == nil {
			t.Fatal("my_arg was not registered")
		}
		if val, err := resolve.AsValue[*resolve.IntegerValue](gotArg); err != nil || val.Value() != 100 {
			t.Errorf("my_arg = %v, want 100 (preserved)", gotArg)
		}
	})
}
