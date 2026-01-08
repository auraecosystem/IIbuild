// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestSetDefaults(t *testing.T) {
	// Helper to extract the internal targetDefaults map for verification.
	getTargetDefaults := func(scope *resolve.Scope) map[string]*resolve.Scope {
		ctx, ok := scope.ExecContext().(*scopeContext)
		if !ok {
			t.Fatal("scope context is not *scopeContext")
		}
		return ctx.targetDefaults
	}

	tests := []struct {
		name       string
		targetType string
		// Block content: foo = "bar"
		block       *parse.BlockNode
		wantScope   map[string]resolve.Value
		wantErrKind syntax.ErrKind
	}{
		{
			name:       "success",
			targetType: "executable",
			block: &parse.BlockNode{
				Statements: []parse.Node{
					&parse.BinaryOpNode{
						Op:    syntax.MakeToken(syntax.TokenEqual, "="),
						Left:  &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenIdentifier, "foo")},
						Right: &parse.LiteralNode{Token: syntax.MakeToken(syntax.TokenString, "\"bar\"")},
					},
				},
			},
			wantScope: map[string]resolve.Value{
				"foo": resolve.NewOriginlessStringValue("bar"),
			},
			wantErrKind: syntax.ErrNone,
		},
		{
			name:       "clobber existing",
			targetType: "executable",
			block: &parse.BlockNode{
				Statements: []parse.Node{
					&parse.BinaryOpNode{
						Op:    syntax.MakeToken(syntax.TokenEqual, "="),
						Left:  &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenIdentifier, "baz")},
						Right: &parse.LiteralNode{Token: syntax.MakeToken(syntax.TokenInteger, "42")},
					},
				},
			},
			wantScope: map[string]resolve.Value{
				"baz": resolve.NewOriginlessIntegerValue(42),
			},
			wantErrKind: syntax.ErrNone,
		},
		{
			name:       "empty block",
			targetType: "source_set",
			block: &parse.BlockNode{
				Statements: []parse.Node{},
			},
			wantScope:   map[string]resolve.Value{},
			wantErrKind: syntax.ErrNone,
		},
	}

	// Initialize environment.
	settings := NewSettings(&environment.BuildSettings{})
	scope := settings.NewScope()
	f := &setDefaultsFunction{}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args := []resolve.Value{
				resolve.NewOriginlessStringValue(tc.targetType),
			}
			callNode := &parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "set_defaults"),
			}

			_, err := f.Run(scope, callNode, args, tc.block)

			wantErr := tc.wantErrKind != syntax.ErrNone
			gotErr := err != nil

			if gotErr != wantErr {
				t.Fatalf("Run() got err=%v, wantErrKind=%v", err, tc.wantErrKind)
			}
			if gotErr {
				if match, gotErrKind := syntax.AsErrKind(err, tc.wantErrKind); match == nil {
					t.Fatalf("Run() got err=%v (kind %s), wantErrKind=%s", err, gotErrKind, tc.wantErrKind)
				}
				return
			}

			// Verify the side effects in the scope context.
			defaults := getTargetDefaults(scope)
			targetScope, ok := defaults[tc.targetType]
			if !ok {
				t.Fatalf("targetDefaults[%q] not found", tc.targetType)
			}

			// Verify values in the generated scope.
			for k, v := range tc.wantScope {
				gotVal := targetScope.Value(k, false)
				if gotVal == nil {
					t.Errorf("Value(%q) is nil, want %v", k, v)
					continue
				}
				// We compare values, ignoring origin nodes because set_defaults copies them.
				if !gotVal.Equal(v) {
					t.Errorf("Value(%q) = %v, want %v", k, gotVal, v)
				}
			}
		})
	}
}

func TestSetDefaults_Arguments(t *testing.T) {
	settings := NewSettings(&environment.BuildSettings{})
	scope := settings.NewScope()
	f := &setDefaultsFunction{}
	block := &parse.BlockNode{Statements: []parse.Node{}}

	for _, tc := range []struct {
		name        string
		args        []resolve.Value
		wantErrKind syntax.ErrKind
	}{
		{
			name:        "no args",
			args:        []resolve.Value{},
			wantErrKind: syntax.ErrArgumentCount,
		},
		{
			name: "too many args",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("executable"),
				resolve.NewOriginlessStringValue("source_set"),
			},
			wantErrKind: syntax.ErrArgumentCount,
		},
		{
			name: "wrong type",
			args: []resolve.Value{
				resolve.NewOriginlessIntegerValue(1),
			},
			wantErrKind: syntax.ErrTypeMismatch,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callNode := &parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "set_defaults"),
			}
			_, err := f.Run(scope, callNode, tc.args, block)
			if err == nil {
				t.Fatalf("Run() succeeded, want error kind %v", tc.wantErrKind)
			}
			if match, gotErrKind := syntax.AsErrKind(err, tc.wantErrKind); match == nil {
				t.Fatalf("Run() got err=%v (kind %s), wantErrKind=%s", err, gotErrKind, tc.wantErrKind)
			}
		})
	}
}
