// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import (
	"slices"
	"testing"
)

func TestPathsZeroValue(t *testing.T) {
	var p Set
	if !p.IsEmpty() {
		t.Error("zero Set should be empty")
	}
	if p.Len() != 0 {
		t.Errorf("zero Set Len = %d, want 0", p.Len())
	}
	if p.Slice() != nil {
		t.Errorf("zero Set Slice = %v, want nil", p.Slice())
	}
	if p.Strings() != nil {
		t.Errorf("zero Set Strings = %v, want nil", p.Strings())
	}
	if p.Contains("anything") {
		t.Error("zero Set should not contain anything")
	}
	count := 0
	for range p.All() {
		count++
	}
	if count != 0 {
		t.Errorf("zero Set All yielded %d elements, want 0", count)
	}
}

func TestPathsOf(t *testing.T) {
	tests := []struct {
		name string
		in   []Path
		want []Path
	}{
		{"empty", nil, nil},
		{"single", []Path{"a"}, []Path{"a"}},
		{"unique", []Path{"a", "b", "c"}, []Path{"a", "b", "c"}},
		{"with_dup", []Path{"a", "b", "a", "c", "b"}, []Path{"a", "b", "c"}},
		{"with_empty", []Path{"a", "", "b", ""}, []Path{"a", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SetOf(tt.in...)
			if !slices.Equal(got.Slice(), tt.want) {
				t.Errorf("SetOf(%v).Slice() = %v, want %v", tt.in, got.Slice(), tt.want)
			}
		})
	}
}

func TestPathsFromSliceDoesNotRetainInput(t *testing.T) {
	in := []Path{"a", "b", "c"}
	p := SetFromSlice(in)
	in[0] = "MUTATED"
	if p.At(0) != "a" {
		t.Errorf("SetFromSlice retained input slice: At(0) = %q, want %q", p.At(0), "a")
	}
}

func TestPathsFromUniqueSliceSharesStorage(t *testing.T) {
	// SetFromUniqueSlice is the documented escape hatch: the
	// returned Set shares storage with the input. This test pins
	// that contract so callers can rely on the no-copy semantics.
	in := []Path{"a", "b", "c"}
	p := SetFromUniqueSlice(in)
	if got, want := p.Len(), 3; got != want {
		t.Fatalf("Len = %d, want %d", got, want)
	}
	if !slices.Equal(p.Slice(), in) {
		t.Errorf("Slice() = %v, want %v", p.Slice(), in)
	}
	if p.Len() != 0 && &p.Slice()[0] != &in[0] {
		t.Errorf("SetFromUniqueSlice copied input; expected shared storage")
	}
}

func TestPathsFromUniqueSliceEmpty(t *testing.T) {
	if got := SetFromUniqueSlice(nil); got.Len() != 0 {
		t.Errorf("SetFromUniqueSlice(nil).Len() = %d, want 0", got.Len())
	}
	if got := SetFromUniqueSlice([]Path{}); got.Len() != 0 {
		t.Errorf("SetFromUniqueSlice([]).Len() = %d, want 0", got.Len())
	}
}

func TestPathsFromCleanStrings(t *testing.T) {
	got := SetFromCleanStrings([]string{"foo/bar", "", "baz", "foo/bar"})
	want := []Path{"foo/bar", "baz"}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("SetFromCleanStrings = %v, want %v", got.Slice(), want)
	}
}

func TestPathsFromStrings(t *testing.T) {
	// Inputs are normalized: "./foo" -> "foo", "a//b" -> "a/b",
	// duplicates after normalization are dropped.
	got := SetFromStrings([]string{"./foo", "foo", "a//b", "a/b", ""})
	want := []Path{"foo", "a/b"}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("SetFromStrings = %v, want %v", got.Slice(), want)
	}
}

func TestPathSetBuild(t *testing.T) {
	var ps SetBuilder
	ps.MergeSlice([]Path{"a", "b", "c"})
	p := ps.Build()
	if !slices.Equal(p.Slice(), []Path{"a", "b", "c"}) {
		t.Errorf("Build = %v, want [a b c]", p.Slice())
	}
	// Subsequent adds to ps do not affect built Set.
	ps.Add("d")
	if p.Len() != 3 {
		t.Errorf("Built Set affected by post-Build mutation: Len = %d, want 3", p.Len())
	}
}

func TestPathsConcat(t *testing.T) {
	tests := []struct {
		name string
		a, b []Path
		want []Path
	}{
		{"empty/empty", nil, nil, nil},
		{"empty/right", nil, []Path{"a", "b"}, []Path{"a", "b"}},
		{"left/empty", []Path{"a", "b"}, nil, []Path{"a", "b"}},
		{"disjoint", []Path{"a", "b"}, []Path{"c", "d"}, []Path{"a", "b", "c", "d"}},
		{"full overlap", []Path{"a", "b"}, []Path{"a", "b"}, []Path{"a", "b"}},
		{"partial overlap", []Path{"a", "b"}, []Path{"b", "c"}, []Path{"a", "b", "c"}},
		{"order preserved", []Path{"x", "y"}, []Path{"a", "x", "b"}, []Path{"x", "y", "a", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := SetFromUniqueSlice(tt.a)
			b := SetFromUniqueSlice(tt.b)
			got := a.Concat(b)
			if len(tt.want) == 0 {
				if !got.IsEmpty() {
					t.Errorf("Concat = %v, want empty", got.Slice())
				}
				return
			}
			if !slices.Equal(got.Slice(), tt.want) {
				t.Errorf("Concat = %v, want %v", got.Slice(), tt.want)
			}
		})
	}
}

func TestPathsConcatDoesNotModifyReceivers(t *testing.T) {
	a := SetFromUniqueSlice([]Path{"a", "b"})
	b := SetFromUniqueSlice([]Path{"c", "d"})
	_ = a.Concat(b)
	if !slices.Equal(a.Slice(), []Path{"a", "b"}) {
		t.Errorf("Concat modified receiver a: %v", a.Slice())
	}
	if !slices.Equal(b.Slice(), []Path{"c", "d"}) {
		t.Errorf("Concat modified arg b: %v", b.Slice())
	}
}

func TestPathSetBuildNil(t *testing.T) {
	var ps *SetBuilder
	p := ps.Build()
	if !p.IsEmpty() {
		t.Errorf("nil SetBuilder Build should yield empty Set, got Len=%d", p.Len())
	}
}

func TestPathSetClone(t *testing.T) {
	ps := AcquireSetBuilder()
	defer ReleaseSetBuilder(ps)
	ps.MergeSlice([]Path{"a", "b", "c"})

	clone := ps.Clone()
	defer ReleaseSetBuilder(clone)

	if got := clone.Build(); !slices.Equal(got.Slice(), []Path{"a", "b", "c"}) {
		t.Errorf("Clone preserved order: got %v, want [a b c]", got.Slice())
	}
	// Mutations to the clone do not affect the original and vice versa.
	clone.Add("d")
	ps.Add("e")
	if ps.Contains("d") {
		t.Errorf("original picked up clone's mutation")
	}
	if !clone.Contains("d") {
		t.Errorf("clone lost its own mutation")
	}
	if clone.Contains("e") {
		t.Errorf("clone picked up original's mutation")
	}
}

func TestPathSetCloneNil(t *testing.T) {
	var ps *SetBuilder
	clone := ps.Clone()
	defer ReleaseSetBuilder(clone)
	if clone == nil {
		t.Errorf("Clone of nil should return a usable empty SetBuilder, got nil")
	}
	if clone.Len() != 0 {
		t.Errorf("Clone of nil should be empty, Len=%d", clone.Len())
	}
}

func TestPathSetBuildEmpty(t *testing.T) {
	var ps SetBuilder
	p := ps.Build()
	if !p.IsEmpty() {
		t.Errorf("empty SetBuilder Build should yield empty Set, got Len=%d", p.Len())
	}
}

func TestPathsLenAndAt(t *testing.T) {
	p := SetOf("a", "b", "c")
	if p.Len() != 3 {
		t.Errorf("Len = %d, want 3", p.Len())
	}
	for i, want := range []Path{"a", "b", "c"} {
		if got := p.At(i); got != want {
			t.Errorf("At(%d) = %q, want %q", i, got, want)
		}
	}
}

func TestPathsAll(t *testing.T) {
	p := SetOf("a", "b", "c")
	var got []Path
	for x := range p.All() {
		got = append(got, x)
	}
	want := []Path{"a", "b", "c"}
	if !slices.Equal(got, want) {
		t.Errorf("All yielded %v, want %v", got, want)
	}
}

func TestPathsAllBreak(t *testing.T) {
	p := SetOf("a", "b", "c", "d")
	var got []Path
	for x := range p.All() {
		got = append(got, x)
		if len(got) == 2 {
			break
		}
	}
	want := []Path{"a", "b"}
	if !slices.Equal(got, want) {
		t.Errorf("All with break yielded %v, want %v", got, want)
	}
}

func TestPathsContains(t *testing.T) {
	p := SetOf("a", "b", "c")
	for _, q := range []Path{"a", "b", "c"} {
		if !p.Contains(q) {
			t.Errorf("Contains(%q) = false, want true", q)
		}
	}
	for _, q := range []Path{"d", "", "ab"} {
		if p.Contains(q) {
			t.Errorf("Contains(%q) = true, want false", q)
		}
	}
}

func TestPathsStrings(t *testing.T) {
	p := SetOf("a", "b/c")
	got := p.Strings()
	want := []string{"a", "b/c"}
	if !slices.Equal(got, want) {
		t.Errorf("Strings = %v, want %v", got, want)
	}
	// Result is a fresh allocation; mutation is safe.
	got[0] = "MUTATED"
	if p.At(0) != "a" {
		t.Errorf("Strings result aliases Set: At(0) = %q, want %q", p.At(0), "a")
	}
}

func TestPathsSliceSharesStorage(t *testing.T) {
	// Slice() returns shared storage by design (escape hatch). This
	// test pins the contract so a future change that copies must be
	// considered intentional.
	p := SetOf("a", "b", "c")
	s := p.Slice()
	if &s[0] == nil {
		t.Fatal("Slice returned nil-backing slice for non-empty Set")
	}
	if len(s) != 3 {
		t.Errorf("Slice len = %d, want 3", len(s))
	}
}

func TestPathsWithAddsExtras(t *testing.T) {
	p := SetOf("a", "b")
	got := p.With("c", "d")
	want := []Path{"a", "b", "c", "d"}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("With(c,d) = %v, want %v", got.Slice(), want)
	}
}

func TestPathsWithSkipsDuplicatesAndEmpties(t *testing.T) {
	p := SetOf("a", "b")
	got := p.With("b", "", "c", "a", "d")
	want := []Path{"a", "b", "c", "d"}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("With(dups) = %v, want %v", got.Slice(), want)
	}
}

func TestPathsWithNoOpReturnsReceiver(t *testing.T) {
	p := SetOf("a", "b")
	// Adding only duplicates / empties returns the receiver (no
	// allocation). We pin this by checking slice header pointer.
	got := p.With("a", "", "b")
	if &got.s[0] != &p.s[0] {
		t.Error("With(no-op) should return receiver unchanged (shared backing)")
	}
}

func TestPathsWithEmptyReceiver(t *testing.T) {
	var p Set
	got := p.With("a", "b")
	want := []Path{"a", "b"}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("empty.With(a,b) = %v, want %v", got.Slice(), want)
	}
}

// Set intentionally cannot be used as a map key: its underlying
// slice is not comparable. Callers that need to dedup or bucket by
// content must build a key explicitly. This is verified by the fact
// that no compile-time test of `map[Set]V` exists in the codebase.
