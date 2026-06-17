// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"testing"
)

func TestInitOutputLocal(t *testing.T) {
	ctx := t.Context()

	// "graph" is stateful and handled by Command.Run, not initOutputLocal;
	// its predicate is build.LocallyNeededSet.OutputLocal (tested in build).
	t.Run("full", func(t *testing.T) {
		fn, err := initOutputLocal(ctx, "full")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !fn(ctx, "anything.o") {
			t.Errorf("full: expected true for every path")
		}
	})

	t.Run("greedy", func(t *testing.T) {
		fn, err := initOutputLocal(ctx, "greedy")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if fn(ctx, "foo.o") {
			t.Errorf("greedy: expected false for .o")
		}
		if !fn(ctx, "foo.h") {
			t.Errorf("greedy: expected true for .h")
		}
	})

	t.Run("minimum", func(t *testing.T) {
		fn, err := initOutputLocal(ctx, "minimum")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if fn(ctx, "foo.o") {
			t.Errorf("minimum: expected false for .o")
		}
		if !fn(ctx, "foo.h") {
			t.Errorf("minimum: expected true for .h")
		}
	})

	t.Run("unknown", func(t *testing.T) {
		if _, err := initOutputLocal(ctx, "bogus"); err == nil {
			t.Fatalf("unknown: expected err, got nil")
		}
	})
}
