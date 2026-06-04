// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"testing"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestGetEnvFunction(t *testing.T) {
	f := getenvFunction{}

	t.Run("existing var", func(t *testing.T) {
		t.Setenv("GONG_TEST_ENV_VAR", "hello_world")
		val, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "getenv"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue("GONG_TEST_ENV_VAR"),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.StringValue](val)
		if err != nil {
			t.Fatalf("expected string value: %v", err)
		}
		if got.RawGNString() != "hello_world" {
			t.Errorf("getenv() = %q; want %q", got.RawGNString(), "hello_world")
		}
	})

	t.Run("non-existing var", func(t *testing.T) {
		val, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "getenv"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue("GONG_NON_EXISTENT_VAR"),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.StringValue](val)
		if err != nil {
			t.Fatalf("expected string value: %v", err)
		}
		if got.RawGNString() != "" {
			t.Errorf("getenv() = %q; want empty string", got.RawGNString())
		}
	})

	t.Run("wrong arg count", func(t *testing.T) {
		_, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "getenv"),
			},
			[]resolve.Value{},
		)
		if err == nil {
			t.Error("expected error, got nil")
		}
	})

	t.Run("wrong arg type", func(t *testing.T) {
		_, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "getenv"),
			},
			[]resolve.Value{
				resolve.NewOriginlessBooleanValue(true),
			},
		)
		if err == nil {
			t.Error("expected error, got nil")
		}
	})
}
