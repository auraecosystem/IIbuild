// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func runToolchain(t *testing.T, input string) (*Toolchain, error) {
	t.Helper()

	tokens, err := syntax.Tokenize(mockInput{
		displayName: t.Name(),
		contents:    input,
	})
	if err != nil {
		t.Fatalf("failed to tokenize: %v", err)
	}
	root, err := parse.Parse(tokens)
	if err != nil {
		t.Fatalf("failed to parse: %v", err)
	}

	var capturedToolchain *Toolchain
	scope := resolve.NewScope(
		&scopeContext{
			settings:  NewSettings(&environment.BuildSettings{}),
			sourceDir: mustDir(t, "//"),
			itemCollector: func(i Item) {
				if tc, ok := i.(*Toolchain); ok {
					capturedToolchain = tc
				}
			},
		},
		nil,
		map[string]resolve.FunctionInfo{
			"toolchain": &toolchainFunction{},
			"tool":      &toolFunction{},
		},
	)

	_, err = resolve.ExecuteNode(root, scope)
	return capturedToolchain, err
}

func TestToolchain_Run_Valid(t *testing.T) {
	input := `
toolchain("gcc") {
  tool("cc") {
    command = "gcc {{source}} -o {{output}}"
    outputs = [ "{{output}}.o" ]
    description = "CC {{source}}"
  }
}`
	wantTool := &Tool{
		name:        "cc",
		command:     "gcc {{source}} -o {{output}}",
		outputs:     []string{"{{output}}.o"},
		description: "CC {{source}}",
	}

	tc, err := runToolchain(t, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tc == nil {
		t.Fatal("toolchain was not captured")
	}

	if tc.label.Name != "gcc" {
		t.Errorf("expected toolchain name 'gcc', got '%s'", tc.label.Name)
	}
	if len(tc.tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(tc.tools))
	}
	gotTool, ok := tc.tools["cc"]
	if !ok {
		t.Fatal("tool 'cc' not found in toolchain")
	}
	if diff := cmp.Diff(wantTool, gotTool, cmp.AllowUnexported(Tool{}), cmpopts.IgnoreFields(Tool{}, "definedFrom")); diff != "" {
		t.Errorf("tool mismatch (-want +got):\n%s", diff)
	}
}

func TestToolchain_Run_MissingName(t *testing.T) {
	input := `toolchain() {}`
	_, err := runToolchain(t, input)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var targetErr resolve.ArgumentCountError
	if !errors.As(err, &targetErr) {
		t.Errorf("expected ArgumentCountError, got %T: %v", err, err)
	}
}

func TestToolchain_Run_ToolMissingCommand(t *testing.T) {
	input := `
toolchain("gcc") {
  tool("cc") {
    outputs = [ "foo" ]
  }
}`
	_, err := runToolchain(t, input)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var targetErr ToolError
	if !errors.As(err, &targetErr) {
		t.Errorf("expected ToolError, got %T: %v", err, err)
	}
}

func TestToolchain_Run_ToolAction(t *testing.T) {
	input := `
toolchain("gcc") {
  tool("action") {
    outputs = [ "foo" ]
  }
}`
	wantTool := &Tool{
		name:    "action",
		outputs: []string{"foo"},
	}

	tc, err := runToolchain(t, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tc == nil {
		t.Fatal("toolchain was not captured")
	}

	gotTool, ok := tc.tools["action"]
	if !ok {
		t.Fatal("tool 'action' not found in toolchain")
	}
	if diff := cmp.Diff(wantTool, gotTool, cmp.AllowUnexported(Tool{}), cmpopts.IgnoreFields(Tool{}, "definedFrom")); diff != "" {
		t.Errorf("tool mismatch (-want +got):\n%s", diff)
	}
}

func TestToolchain_Run_ToolOutsideToolchain(t *testing.T) {
	input := `
tool("cc") {
  command = "gcc"
}`
	_, err := runToolchain(t, input)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	var targetErr *ToolOutsideToolchain
	if !errors.As(err, &targetErr) {
		t.Errorf("expected ToolOutsideToolchain, got %T: %v", err, err)
	}
}
