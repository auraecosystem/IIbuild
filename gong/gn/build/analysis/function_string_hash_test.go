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

func TestStringHashFunction(t *testing.T) {
	f := stringHashFunction{}

	t.Run("basic", func(t *testing.T) {
		val, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "string_hash"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue("abc"),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.StringValue](val)
		if err != nil {
			t.Fatalf("expected string value: %v", err)
		}
		// SHA256 of "abc" is ba7816bf...
		if got.RawGNString() != "ba7816bf" {
			t.Errorf("string_hash(\"abc\") = %q; want %q", got.RawGNString(), "ba7816bf")
		}
	})

	t.Run("wrong arg count", func(t *testing.T) {
		_, err := f.Run(
			nil,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "string_hash"),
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
				Function: syntax.MakeToken(syntax.TokenIdentifier, "string_hash"),
			},
			[]resolve.Value{
				resolve.NewOriginlessIntegerValue(42),
			},
		)
		if err == nil {
			t.Error("expected error, got nil")
		}
	})
}
