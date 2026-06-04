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

func TestStringJoinFunction(t *testing.T) {
	f := stringJoinFunction{}

	t.Run("basic", func(t *testing.T) {
		val, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "string_join"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue(", "),
				resolve.NewOriginlessListValue([]resolve.Value{
					resolve.NewOriginlessStringValue("a"),
					resolve.NewOriginlessStringValue("b"),
					resolve.NewOriginlessStringValue("c"),
				}),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.StringValue](val)
		if err != nil {
			t.Fatalf("expected string value: %v", err)
		}
		if got.RawGNString() != "a, b, c" {
			t.Errorf("string_join() = %q; want %q", got.RawGNString(), "a, b, c")
		}
	})

	t.Run("empty list", func(t *testing.T) {
		val, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "string_join"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue(", "),
				resolve.NewOriginlessListValue([]resolve.Value{}),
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
			t.Errorf("string_join() = %q; want empty string", got.RawGNString())
		}
	})

	t.Run("non-string item in list", func(t *testing.T) {
		_, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "string_join"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue(", "),
				resolve.NewOriginlessListValue([]resolve.Value{
					resolve.NewOriginlessStringValue("a"),
					resolve.NewOriginlessIntegerValue(42),
				}),
			},
		)
		if err == nil {
			t.Error("expected error, got nil")
		}
	})

	t.Run("wrong arg count", func(t *testing.T) {
		_, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "string_join"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue(", "),
			},
		)
		if err == nil {
			t.Error("expected error, got nil")
		}
	})
}
