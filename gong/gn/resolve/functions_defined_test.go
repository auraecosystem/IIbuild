// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resolve

import (
	"testing"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestDefinedFunction(t *testing.T) {
	scope := NewScope(nil, nil, nil)
	fooVal := &StringValue{value: "bar"}
	scope.SetValue("foo", fooVal, nil)

	// Create a scope `a` containing `b`
	nestedScope := scope.NewNestedScope()
	nestedScope.SetValue("b", &StringValue{value: "c"}, nil)
	scope.SetValue("a", &ScopeValue{scope: nestedScope}, nil)

	f := DefinedFunction{}

	tests := []struct {
		name string
		arg  parse.Node
		want bool
	}{
		{
			name: "defined identifier",
			arg: &parse.IdentifierNode{
				Value: syntax.MakeToken(syntax.TokenIdentifier, "foo"),
			},
			want: true,
		},
		{
			name: "undefined identifier",
			arg: &parse.IdentifierNode{
				Value: syntax.MakeToken(syntax.TokenIdentifier, "missing"),
			},
			want: false,
		},
		{
			name: "defined accessor",
			arg: &parse.AccessorNode{
				Base: syntax.MakeToken(syntax.TokenIdentifier, "a"),
				Member: &parse.IdentifierNode{
					Value: syntax.MakeToken(syntax.TokenIdentifier, "b"),
				},
			},
			want: true,
		},
		{
			name: "undefined accessor member",
			arg: &parse.AccessorNode{
				Base: syntax.MakeToken(syntax.TokenIdentifier, "a"),
				Member: &parse.IdentifierNode{
					Value: syntax.MakeToken(syntax.TokenIdentifier, "missing"),
				},
			},
			want: false,
		},
		{
			name: "undefined accessor base",
			arg: &parse.AccessorNode{
				Base: syntax.MakeToken(syntax.TokenIdentifier, "missingBase"),
				Member: &parse.IdentifierNode{
					Value: syntax.MakeToken(syntax.TokenIdentifier, "b"),
				},
			},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			listNode := &parse.ListNode{
				Contents: []parse.Node{tc.arg},
			}
			callNode := &parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "defined"),
				Args:     listNode,
			}

			val, err := f.RunNode(scope, callNode)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			boolVal, ok := val.(*BooleanValue)
			if !ok {
				t.Fatalf("expected BooleanValue, got %T", val)
			}
			if boolVal.value != tc.want {
				t.Errorf("got %v, want %v", boolVal.value, tc.want)
			}
		})
	}
}
