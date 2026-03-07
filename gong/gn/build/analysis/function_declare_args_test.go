// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"testing"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestDeclareArgsFunction(t *testing.T) {
	scope := resolve.NewScope(nil, nil, nil)

	// declare_args() { foo = "bar" }
	block := &parse.BlockNode{
		ResultMode: parse.DiscardsResult,
		BeginToken: syntax.MakeToken(syntax.TokenLeftBrace, "{"),
		End:        parse.EndNode{Value: syntax.MakeToken(syntax.TokenRightBrace, "}")},
		Statements: []parse.Node{
			&parse.BinaryOpNode{
				Op:    syntax.MakeToken(syntax.TokenEqual, "="),
				Left:  &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenIdentifier, "foo")},
				Right: &parse.LiteralNode{Token: syntax.MakeToken(syntax.TokenString, "\"bar\"")},
			},
		},
	}

	call := &parse.FunctionCallNode{
		Function: syntax.MakeToken(syntax.TokenIdentifier, "declare_args"),
		Block:    block,
	}

	f := declareArgsFunction{}
	_, err := f.Run(scope, call, nil, block)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	val := scope.Value("foo", false)
	if val == nil {
		t.Fatalf("foo not set in scope")
	}

	strVal, ok := val.(*resolve.StringValue)
	if !ok {
		t.Fatalf("expected string value, got %T", val)
	}

	if strVal.RawGNString() != "bar" {
		t.Errorf("got %q, want \"bar\"", strVal.RawGNString())
	}
}
