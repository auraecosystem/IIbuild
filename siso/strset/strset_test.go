// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package strset

import (
	"fmt"
	"slices"
	"sync"
	"testing"
)

func TestAddPreservesOrder(t *testing.T) {
	var s Set
	inputs := []string{"a", "b", "a", "", "c", "b", "d"}
	for _, x := range inputs {
		s.Add(x)
	}
	got := s.All()
	want := []string{"a", "b", "c", "d"}
	if !slices.Equal(got, want) {
		t.Errorf("All() = %v, want %v", got, want)
	}
	if s.Len() != 4 {
		t.Errorf("Len() = %d, want 4", s.Len())
	}
}

func TestAddAll(t *testing.T) {
	var s Set
	n := s.AddAll([]string{"a", "b", "c"})
	if n != 3 {
		t.Errorf("AddAll first: %d, want 3", n)
	}
	n = s.AddAll([]string{"b", "d", "a", "e"})
	if n != 2 {
		t.Errorf("AddAll second: %d, want 2", n)
	}
	got := s.All()
	want := []string{"a", "b", "c", "d", "e"}
	if !slices.Equal(got, want) {
		t.Errorf("All() = %v, want %v", got, want)
	}
}

func TestContains(t *testing.T) {
	var s Set
	s.Add("alpha")
	if !s.Contains("alpha") {
		t.Error("Contains(alpha) = false")
	}
	if s.Contains("beta") {
		t.Error("Contains(beta) = true")
	}
	if s.Contains("") {
		t.Error("Contains(empty) = true")
	}
}

func TestEmptyIgnored(t *testing.T) {
	var s Set
	if s.Add("") {
		t.Error(`Add("") = true, want false`)
	}
	if s.Len() != 0 {
		t.Errorf("Len() after Add(empty) = %d, want 0", s.Len())
	}
}

func TestReset(t *testing.T) {
	var s Set
	s.AddAll([]string{"a", "b", "c"})
	s.Reset()
	if s.Len() != 0 {
		t.Errorf("Len() after Reset = %d, want 0", s.Len())
	}
	s.Add("a")
	if s.Len() != 1 || s.All()[0] != "a" {
		t.Errorf("Add after Reset: Len=%d All=%v", s.Len(), s.All())
	}
}

func TestPool(t *testing.T) {
	s := Acquire()
	s.AddAll([]string{"a", "b"})
	Release(s)
	// After Release, the next Acquire must yield an empty set
	// (regardless of which underlying instance the pool returns).
	s2 := Acquire()
	if s2.Len() != 0 {
		t.Errorf("Acquire returned non-empty set: %v", s2.All())
	}
	Release(s2)
}

// TestResetClearsOrderArray verifies that Reset zeros out the
// underlying order array. Without that, pooled Sets pin the strings
// of every previous user across pool reuse.
func TestResetClearsOrderArray(t *testing.T) {
	var s Set
	s.AddAll([]string{"alpha", "beta", "gamma"})
	s.Reset()
	tail := s.order[:cap(s.order)]
	for i, x := range tail {
		if x != "" {
			t.Errorf("order[%d] = %q after Reset, want empty", i, x)
		}
	}
}

func TestPoolConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for id := range 16 {
		wg.Go(func() {
			for pass := range 256 {
				s := Acquire()
				for i := range 32 {
					s.Add(fmt.Sprintf("g%d/pass%d/file%d", id, pass, i))
				}
				if s.Len() != 32 {
					t.Errorf("g%d pass %d: Len=%d, want 32", id, pass, s.Len())
					Release(s)
					return
				}
				Release(s)
			}
		})
	}
	wg.Wait()
}
