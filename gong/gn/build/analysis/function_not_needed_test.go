// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestNotNeededFunction(t *testing.T) {
	f := notNeededFunction{}

	setupScope := func() *resolve.Scope {
		buildSettings := &environment.BuildSettings{}
		srcDir, _ := fs.MakeSourceDir("//")
		scope := resolve.NewScope(
			&scopeContext{
				settings:  NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{})),
				sourceDir: srcDir,
			},
			nil,
			nil,
		)
		return scope
	}

	t.Run("list of variables", func(t *testing.T) {
		scope := setupScope()
		scope.SetValue("a", resolve.NewOriginlessIntegerValue(1), nil)
		scope.SetValue("b", resolve.NewOriginlessIntegerValue(2), nil)

		// Verify they are unused initially
		if err := scope.CheckForUnusedVars(); err == nil {
			t.Error("expected unused vars error, got nil")
		}

		_, err := f.Run(
			scope,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "not_needed"),
			},
			[]resolve.Value{
				resolve.NewOriginlessListValue([]resolve.Value{
					resolve.NewOriginlessStringValue("a"),
				}),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}

		// 'a' is marked as used, but 'b' is still unused
		err = scope.CheckForUnusedVars()
		if err == nil {
			t.Error("expected unused vars error for 'b', got nil")
		}

		// Mark 'b' as not needed too
		_, err = f.Run(
			scope,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "not_needed"),
			},
			[]resolve.Value{
				resolve.NewOriginlessListValue([]resolve.Value{
					resolve.NewOriginlessStringValue("b"),
				}),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if err := scope.CheckForUnusedVars(); err != nil {
			t.Errorf("expected no unused vars, got: %v", err)
		}
	})

	t.Run("star", func(t *testing.T) {
		scope := setupScope()
		scope.SetValue("a", resolve.NewOriginlessIntegerValue(1), nil)
		scope.SetValue("b", resolve.NewOriginlessIntegerValue(2), nil)

		_, err := f.Run(
			scope,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "not_needed"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue("*"),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}

		if err := scope.CheckForUnusedVars(); err != nil {
			t.Errorf("expected no unused vars, got: %v", err)
		}
	})

	t.Run("star with exclusions", func(t *testing.T) {
		scope := setupScope()
		scope.SetValue("a", resolve.NewOriginlessIntegerValue(1), nil)
		scope.SetValue("b", resolve.NewOriginlessIntegerValue(2), nil)

		_, err := f.Run(
			scope,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "not_needed"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue("*"),
				resolve.NewOriginlessListValue([]resolve.Value{
					resolve.NewOriginlessStringValue("b"),
				}),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}

		// 'a' is marked as used, 'b' is excluded so still unused
		err = scope.CheckForUnusedVars()
		if err == nil {
			t.Error("expected unused vars error for 'b', got nil")
		}
	})

	t.Run("nested scope", func(t *testing.T) {
		scope := setupScope()
		nestedScope := scope.NewNestedScope()
		nestedScope.SetValue("a", resolve.NewOriginlessIntegerValue(1), nil)

		scopeVal := resolve.NewScopeValue(nestedScope)

		_, err := f.Run(
			scope,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "not_needed"),
			},
			[]resolve.Value{
				scopeVal,
				resolve.NewOriginlessListValue([]resolve.Value{
					resolve.NewOriginlessStringValue("a"),
				}),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}

		if err := nestedScope.CheckForUnusedVars(); err != nil {
			t.Errorf("expected no unused vars in nested scope, got: %v", err)
		}
	})
}
