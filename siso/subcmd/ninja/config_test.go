// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"context"
	"testing"
)

func TestInitOutputLocal(t *testing.T) {
	ctx := context.Background()

	t.Run("full", func(t *testing.T) {
		fn, set, err := initOutputLocal("full")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if set != nil {
			t.Errorf("full: set should be nil")
		}
		if !fn(ctx, "anything.o") {
			t.Errorf("full: expected true for every path")
		}
	})

	t.Run("greedy", func(t *testing.T) {
		fn, set, err := initOutputLocal("greedy")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if set != nil {
			t.Errorf("greedy: set should be nil")
		}
		if fn(ctx, "foo.o") {
			t.Errorf("greedy: expected false for .o")
		}
		if !fn(ctx, "foo.h") {
			t.Errorf("greedy: expected true for .h")
		}
	})

	t.Run("minimum", func(t *testing.T) {
		fn, set, err := initOutputLocal("minimum")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if set != nil {
			t.Errorf("minimum: set should be nil")
		}
		if fn(ctx, "foo.o") {
			t.Errorf("minimum: expected false for .o")
		}
		if !fn(ctx, "foo.h") {
			t.Errorf("minimum: expected true for .h")
		}
	})

	t.Run("graph", func(t *testing.T) {
		fn, set, err := initOutputLocal("graph")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if set == nil {
			t.Fatalf("graph: set should be non-nil")
		}
		// Before Freeze, the closure is conservative: everything locally-needed.
		if !fn(ctx, "any/path.o") {
			t.Errorf("graph pre-freeze: expected true")
		}
		set.Freeze() // simulate scheduler finish with empty map
		if fn(ctx, "any/path.o") {
			t.Errorf("graph post-freeze empty: expected false")
		}
	})

	t.Run("unknown", func(t *testing.T) {
		_, _, err := initOutputLocal("bogus")
		if err == nil {
			t.Fatalf("unknown: expected err, got nil")
		}
	})
}
