// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import (
	"fmt"
	"slices"
	"sync"
	"testing"
)

func TestPathSetAddPreservesOrder(t *testing.T) {
	var ps SetBuilder
	inputs := []Path{"a", "b", "a", "", "c", "b", "d"}
	for _, p := range inputs {
		ps.Add(p)
	}
	got := ps.Slice()
	want := []Path{"a", "b", "c", "d"}
	if !slices.Equal(got, want) {
		t.Errorf("Set() = %v, want %v", got, want)
	}
	if ps.Len() != 4 {
		t.Errorf("Len() = %d, want 4", ps.Len())
	}
}

func TestPathSetAddAll(t *testing.T) {
	var ps SetBuilder
	n := ps.MergeSlice([]Path{"a", "b", "c"})
	if n != 3 {
		t.Errorf("AddAll first: %d, want 3", n)
	}
	n = ps.MergeSlice([]Path{"b", "d", "a", "e"})
	if n != 2 {
		t.Errorf("AddAll second: %d, want 2", n)
	}
	got := ps.Slice()
	want := []Path{"a", "b", "c", "d", "e"}
	if !slices.Equal(got, want) {
		t.Errorf("Set() = %v, want %v", got, want)
	}
}

func TestPathSetContains(t *testing.T) {
	var ps SetBuilder
	ps.Add("alpha")
	if !ps.Contains("alpha") {
		t.Error("Contains(alpha) = false")
	}
	if ps.Contains("beta") {
		t.Error("Contains(beta) = true")
	}
	if ps.Contains("") {
		t.Error("Contains(empty) = true")
	}
}

func TestPathSetEmptyIgnored(t *testing.T) {
	var ps SetBuilder
	if ps.Add("") {
		t.Error("Add(\"\") = true, want false")
	}
	if ps.Len() != 0 {
		t.Errorf("Len() after Add(empty) = %d, want 0", ps.Len())
	}
}

func TestPathSetReset(t *testing.T) {
	var ps SetBuilder
	ps.MergeSlice([]Path{"a", "b", "c"})
	ps.Reset()
	if ps.Len() != 0 {
		t.Errorf("Len() after Reset = %d, want 0", ps.Len())
	}
	ps.Add("a")
	if ps.Len() != 1 || ps.Slice()[0] != "a" {
		t.Errorf("Add after Reset: Len=%d Set=%v", ps.Len(), ps.Slice())
	}
}

func TestPathSetPool(t *testing.T) {
	ps := AcquireSetBuilder()
	ps.MergeSlice([]Path{"a", "b"})
	ReleaseSetBuilder(ps)
	// After Release, the set should be empty for the next Acquire.
	// We can't guarantee we get the same ps back from the pool, but
	// any set we get should be empty.
	ps2 := AcquireSetBuilder()
	if ps2.Len() != 0 {
		t.Errorf("Acquire returned non-empty set: %v", ps2.Slice())
	}
	ReleaseSetBuilder(ps2)
}

// TestPathSetResetClearsOrderArray verifies that Reset zeros out the
// underlying order array. Without that, pooled PathSets pin the
// Path strings of every previous user across pool reuse.
func TestPathSetResetClearsOrderArray(t *testing.T) {
	var ps SetBuilder
	ps.MergeSlice([]Path{"alpha", "beta", "gamma"})
	ps.Reset()
	// Look at the slice's capacity to inspect the underlying array.
	tail := ps.order[:cap(ps.order)]
	for i, p := range tail {
		if p != "" {
			t.Errorf("order[%d] = %q after Reset, want empty", i, p)
		}
	}
}

func TestPathSetPoolConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for id := range 16 {
		wg.Go(func() {
			for pass := range 256 {
				ps := AcquireSetBuilder()
				for i := range 32 {
					ps.Add(Path(fmt.Sprintf("g%d/pass%d/file%d", id, pass, i)))
				}
				if ps.Len() != 32 {
					t.Errorf("g%d pass %d: Len=%d, want 32", id, pass, ps.Len())
					ReleaseSetBuilder(ps)
					return
				}
				ReleaseSetBuilder(ps)
			}
		})
	}
	wg.Wait()
}
