// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninjawriter

import (
	"bytes"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func mustDir(t *testing.T, path string) fs.SourceDir {
	t.Helper()
	d, err := fs.MakeSourceDir(path)
	if err != nil {
		t.Fatalf("failed to make source dir %q: %v", path, err)
	}
	return d
}

type fakeExecContext struct{}

func (fakeExecContext) BaseConfig() *resolve.Scope         { return &resolve.Scope{} }
func (fakeExecContext) NestedContext() resolve.ExecContext { return &fakeExecContext{} }

type toolchainRunner struct {
	dir    fs.SourceDir
	result *graph.Toolchain
}

func (toolchainRunner) IsTarget() bool    { return true }
func (toolchainRunner) HelpShort() string { return "" }
func (toolchainRunner) Help() string      { return "" }
func (f *toolchainRunner) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	nameValue, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, err
	}
	f.result, err = graph.NewToolchain(f.dir, scope, call, nameValue, block)
	if err != nil {
		return nil, err
	}
	return nil, nil
}

func execToolchain(t *testing.T, input string) (*graph.Toolchain, error) {
	t.Helper()

	tokens, err := syntax.Tokenize(syntax.LiteralInput{
		CustomName: t.Name(),
		Bytes:      []byte(input),
	})
	if err != nil {
		t.Fatalf("failed to tokenize: %v", err)
	}
	root, err := parse.Parse(tokens)
	if err != nil {
		t.Fatalf("failed to parse: %v", err)
	}

	runner := &toolchainRunner{dir: mustDir(t, "//")}
	scope := resolve.NewScope(&fakeExecContext{}, nil, map[string]resolve.FunctionInfo{
		"toolchain": runner,
		"tool":      graph.ToolFunction{},
	})

	_, err = resolve.ExecuteNode(root, scope)
	return runner.result, err
}

func TestWriteToolchain(t *testing.T) {
	input := `
toolchain("gcc") {
  tool("cc") {
    command = "gcc -c \${in} -o \${out}"
    description = "CC \${out}"
  }
  tool("alink") {
    command = "ar rcs \${out} \${in}"
    description = "AR \${out}"
  }
}`
	want := `rule alink
  command = ar rcs ${out} ${in}
  description = AR ${out}

rule cc
  command = gcc -c ${in} -o ${out}
  description = CC ${out}

`

	tc, err := execToolchain(t, input)
	if err != nil {
		t.Fatalf("execToolchain()=%v; want nil err", err)
	}

	var buf bytes.Buffer
	err = WriteToolchain(&buf, tc)
	if err != nil {
		t.Fatalf("WriteToolchain()=%v; want nil err", err)
	}

	if diff := cmp.Diff(buf.String(), want); diff != "" {
		t.Errorf("WriteToolchain(); diff (-want +got):\n%s", diff)
	}
}
