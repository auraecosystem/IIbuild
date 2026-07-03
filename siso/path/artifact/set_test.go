// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package artifact

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"go.chromium.org/build/siso/path"
)

func TestBuilderAddPreservesOrder(t *testing.T) {
	b := acquireBuilder()
	defer releaseBuilder(b)
	inputs := []Artifact{
		File("a.h"),
		Dir("gen"),
		File("a.h"), // duplicate
		File(""),    // zero-path, dropped
		File("gen"), // file kind of an existing dir path: distinct entry
		Dir("gen"),  // duplicate
		File("b.cc"),
	}
	for _, in := range inputs {
		b.Add(in)
	}
	got := b.Freeze()
	want := []Artifact{File("a.h"), Dir("gen"), File("gen"), File("b.cc")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("Freeze() = %v, want %v", got.Slice(), want)
	}
	if got.Len() != 4 || b.Len() != 4 {
		t.Errorf("Len: set=%d builder=%d, want 4", got.Len(), b.Len())
	}
}

func TestBuilderContains(t *testing.T) {
	b := acquireBuilder()
	defer releaseBuilder(b)
	b.Add(File("x"))
	if !b.Contains(File("x")) {
		t.Error("Contains(file x) = false")
	}
	// Identity is exact Artifact equality: the dir kind of the same path
	// is a distinct member.
	if b.Contains(Dir("x")) {
		t.Error("Contains(dir x) = true; kinds must be distinct members")
	}
}

// TestSetFreezeIsIndependent pins the immutability contract: a
// frozen set must not observe later builder mutation, reset, or release.
func TestSetFreezeIsIndependent(t *testing.T) {
	b := acquireBuilder()
	b.AddAll([]Artifact{File("a"), File("b")})
	frozen := b.Freeze()
	b.Add(File("c"))
	b.Reset()
	b.AddAll([]Artifact{File("z1"), File("z2"), File("z3")})
	releaseBuilder(b)

	want := []Artifact{File("a"), File("b")}
	if !slices.Equal(frozen.Slice(), want) {
		t.Errorf("frozen set changed after builder mutation: %v, want %v", frozen.Slice(), want)
	}
}

func TestSetFreezeExactCapacity(t *testing.T) {
	b := acquireBuilder()
	defer releaseBuilder(b)
	for i := range 100 {
		b.Add(File(path.Path(fmt.Sprintf("f%d", i))))
	}
	s := b.Freeze()
	if got := cap(s.Slice()); got != s.Len() {
		t.Errorf("frozen set capacity = %d, want exactly %d (no slack)", got, s.Len())
	}
}

func TestSetZeroValue(t *testing.T) {
	var s Set
	if s.Len() != 0 {
		t.Errorf("zero value Len() = %d, want 0", s.Len())
	}
	for range s.All() {
		t.Error("zero value All() yielded an element")
	}
	s2 := s.With(File("a"))
	if s2.Len() != 1 || s.Len() != 0 {
		t.Errorf("With on zero value: got %d/%d, want 1/0", s2.Len(), s.Len())
	}
}

func TestSetWith(t *testing.T) {
	s := NewSet(File("a"), Dir("d"))
	s2 := s.With(File("a"), File(""), File("rsp"), File("rsp"))
	want := []Artifact{File("a"), Dir("d"), File("rsp")}
	if !slices.Equal(s2.Slice(), want) {
		t.Errorf("With = %v, want %v", s2.Slice(), want)
	}
	// No additions returns the receiver unchanged.
	s3 := s.With(File("a"))
	if !slices.Equal(s3.Slice(), s.Slice()) {
		t.Errorf("no-op With = %v, want %v", s3.Slice(), s.Slice())
	}
	if got := cap(s2.Slice()); got != s2.Len() {
		t.Errorf("With result capacity = %d, want exactly %d", got, s2.Len())
	}
}

func TestCollect(t *testing.T) {
	a := NewSet(File("a"), Dir("d"))
	b := NewSet(File("b"), File("a")) // "a" overlaps across seqs
	got := Collect(a.All(), b.All())
	want := []Artifact{File("a"), Dir("d"), File("b")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("Collect = %v, want %v", got.Slice(), want)
	}
}

// TestCollectFunc pins the contract that keep runs exactly once
// per distinct target, including for targets it rejects: a rejected
// duplicate must not trigger a second keep call (in the pipeline, keep
// performs a stat syscall).
func TestCollectFunc(t *testing.T) {
	seq := func(yield func(Artifact) bool) {
		for _, t := range []Artifact{
			File("keep1"),
			File("reject"),
			File("keep1"),  // dup of kept
			File("reject"), // dup of rejected: keep must not re-run
			File("keep2"),
			File(""), // zero-path: dropped before keep
		} {
			if !yield(t) {
				return
			}
		}
	}
	calls := map[Artifact]int{}
	got := CollectFunc(func(tt Artifact) bool {
		calls[tt]++
		return tt.Path() != "reject"
	}, seq)
	want := []Artifact{File("keep1"), File("keep2")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("CollectFunc = %v, want %v", got.Slice(), want)
	}
	for tt, n := range calls {
		if n != 1 {
			t.Errorf("keep(%v) called %d times, want exactly 1", tt, n)
		}
	}
	if len(calls) != 3 {
		t.Errorf("keep saw %d distinct targets, want 3", len(calls))
	}
}

func TestSetUnion(t *testing.T) {
	a := NewSet(File("a"), File("b"))
	b := NewSet(File("b"), Dir("d"))
	c := NewSet(File("a"))
	got := a.Union(b, c)
	want := []Artifact{File("a"), File("b"), Dir("d")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("Union = %v, want %v", got.Slice(), want)
	}
	// Nothing to add returns the receiver as-is.
	same := a.Union(NewSet(), c)
	if !slices.Equal(same.Slice(), a.Slice()) {
		t.Errorf("no-op Union = %v, want %v", same.Slice(), a.Slice())
	}
	var zero Set
	if got := zero.Union(a); !slices.Equal(got.Slice(), a.Slice()) {
		t.Errorf("zero.Union = %v, want %v", got.Slice(), a.Slice())
	}
}

func TestSetAllEarlyBreak(t *testing.T) {
	s := NewSet(File("a"), File("b"), File("c"))
	n := 0
	for range s.All() {
		n++
		if n == 2 {
			break
		}
	}
	if n != 2 {
		t.Errorf("early break iterated %d, want 2", n)
	}
}

func TestBuilderAddSeq(t *testing.T) {
	src := NewSet(File("a"), Dir("d"))
	b := acquireBuilder()
	defer releaseBuilder(b)
	b.Add(File("a"))
	if n := b.AddSeq(src.All()); n != 1 {
		t.Errorf("AddSeq added %d, want 1 (a is a duplicate)", n)
	}
}

// TestReleaseBuilderDropsOversized pins the pool retention cap:
// releasing an outlier-sized builder must not park its capacity in the
// pool. Observable contract: release must tolerate oversized builders
// (no panic, no reset requirement) and any acquire must hand back an
// empty builder.
func TestReleaseBuilderDropsOversized(t *testing.T) {
	b := acquireBuilder()
	for i := range maxPooledBuilderCap + 100 {
		b.Add(File(path.Path(fmt.Sprintf("f%d", i))))
	}
	releaseBuilder(b)
	b2 := acquireBuilder()
	defer releaseBuilder(b2)
	if b2.Len() != 0 {
		t.Errorf("Acquire returned non-empty builder: %d entries", b2.Len())
	}
}

func TestBuilderPoolConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for pass := range 128 {
				b := acquireBuilder()
				for i := range 32 {
					b.Add(File(path.Path(fmt.Sprintf("g%d/p%d/f%d", g, pass, i))))
				}
				s := b.Freeze()
				if s.Len() != 32 || b.Len() != 32 {
					t.Errorf("g%d p%d: set=%d builder=%d, want 32", g, pass, s.Len(), b.Len())
				}
				releaseBuilder(b)
				if s.Len() != 32 {
					t.Errorf("g%d p%d: frozen set corrupted after release: %d", g, pass, s.Len())
				}
			}
		})
	}
	wg.Wait()
}
