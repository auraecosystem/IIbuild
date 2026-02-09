// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"strings"
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestToolchain_Run(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantErr   string
		checkFunc func(*testing.T, *Toolchain)
	}{
		{
			name: "valid toolchain with tool",
			input: `
toolchain("gcc") {
  tool("cc") {
    command = "gcc {{source}} -o {{output}}"
    outputs = [ "{{output}}.o" ]
    description = "Compiling {{source}}"
  }
}`,
			checkFunc: func(t *testing.T, tc *Toolchain) {
				if tc.label.Name != "gcc" {
					t.Errorf("expected toolchain name 'gcc', got '%s'", tc.label.Name)
				}
				if len(tc.tools) != 1 {
					t.Fatalf("expected 1 tool, got %d", len(tc.tools))
				}
				tool, ok := tc.tools["cc"]
				if !ok {
					t.Fatal("expected tool 'cc' to be defined")
				}
				if tool.command != "gcc {{source}} -o {{output}}" {
					t.Errorf("unexpected command: %s", tool.command)
				}
				if len(tool.outputs) != 1 || tool.outputs[0] != "{{output}}.o" {
					t.Errorf("unexpected outputs: %v", tool.outputs)
				}
				if tool.description != "Compiling {{source}}" {
					t.Errorf("unexpected description: %s", tool.description)
				}
			},
		},
		{
			name:    "toolchain missing name",
			input:   `toolchain() {}`,
			wantErr: "Incorrect arguments",
		},
		{
			name: "tool missing command",
			input: `
toolchain("gcc") {
  tool("cc") {
    outputs = [ "foo" ]
  }
}`,
			wantErr: "requires 'command' to be defined",
		},
		{
			name: "tool action missing command ok",
			input: `
toolchain("gcc") {
  tool("action") {
    outputs = [ "foo" ]
  }
}`,
			checkFunc: func(t *testing.T, tc *Toolchain) {
				tool, ok := tc.tools["action"]
				if !ok {
					t.Fatal("expected tool 'action' to be defined")
				}
				if tool.command != "" {
					t.Errorf("expected empty command for action, got '%s'", tool.command)
				}
			},
		},
		{
			name: "tool outside toolchain",
			input: `
tool("cc") {
  command = "gcc"
}`,
			wantErr: "not inside toolchain()",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens, err := syntax.Tokenize(mockInput{
				displayName: tc.name,
				contents:    tc.input,
			})
			if err != nil {
				t.Fatalf("failed to tokenize: %v", err)
			}
			root, err := parse.Parse(tokens)
			if err != nil {
				t.Fatalf("failed to parse: %v", err)
			}

			var capturedToolchain *Toolchain
			itemCollector := func(i Item) {
				if tc, ok := i.(*Toolchain); ok {
					capturedToolchain = tc
				}
			}

			scope := resolve.NewScope(
				&scopeContext{
					settings:      NewSettings(&environment.BuildSettings{}),
					sourceDir:     mustDir(t, "//"),
					itemCollector: itemCollector,
				},
				nil,
				map[string]resolve.FunctionInfo{
					"toolchain": &toolchainFunction{},
					"tool":      &toolFunction{},
				},
			)

			_, err = resolve.ExecuteNode(root, scope)

			if tc.wantErr != "" {
				if err == nil {
					t.Errorf("expected error containing %q, got nil", tc.wantErr)
				} else if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("expected error containing %q, got %q", tc.wantErr, err.Error())
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				if tc.checkFunc != nil {
					if capturedToolchain == nil {
						t.Fatal("toolchain was not captured")
					}
					tc.checkFunc(t, capturedToolchain)
				}
			}
		})
	}
}
