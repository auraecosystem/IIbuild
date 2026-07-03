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

func TestTargetSetBuilderAddPreservesOrder(t *testing.T) {
	b := acquireTargetSetBuilder()
	defer releaseTargetSetBuilder(b)
	inputs := []Target{
		FileTarget("a.h"),
		DirTarget("gen"),
		FileTarget("a.h"), // duplicate
		FileTarget(""),    // zero-path, dropped
		FileTarget("gen"), // file kind of an existing dir path: distinct entry
		DirTarget("gen"),  // duplicate
		FileTarget("b.cc"),
	}
	for _, in := range inputs {
		b.Add(in)
	}
	got := b.Freeze()
	want := []Target{FileTarget("a.h"), DirTarget("gen"), FileTarget("gen"), FileTarget("b.cc")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("Freeze() = %v, want %v", got.Slice(), want)
	}
	if got.Len() != 4 || b.Len() != 4 {
		t.Errorf("Len: set=%d builder=%d, want 4", got.Len(), b.Len())
	}
}

func TestTargetSetBuilderContains(t *testing.T) {
	b := acquireTargetSetBuilder()
	defer releaseTargetSetBuilder(b)
	b.Add(FileTarget("x"))
	if !b.Contains(FileTarget("x")) {
		t.Error("Contains(file x) = false")
	}
	// Identity is exact Target equality: the dir kind of the same path
	// is a distinct member.
	if b.Contains(DirTarget("x")) {
		t.Error("Contains(dir x) = true; kinds must be distinct members")
	}
}

// TestTargetSetFreezeIsIndependent pins the immutability contract: a
// frozen set must not observe later builder mutation, reset, or release.
func TestTargetSetFreezeIsIndependent(t *testing.T) {
	b := acquireTargetSetBuilder()
	b.AddAll([]Target{FileTarget("a"), FileTarget("b")})
	frozen := b.Freeze()
	b.Add(FileTarget("c"))
	b.Reset()
	b.AddAll([]Target{FileTarget("z1"), FileTarget("z2"), FileTarget("z3")})
	releaseTargetSetBuilder(b)

	want := []Target{FileTarget("a"), FileTarget("b")}
	if !slices.Equal(frozen.Slice(), want) {
		t.Errorf("frozen set changed after builder mutation: %v, want %v", frozen.Slice(), want)
	}
}

func TestTargetSetFreezeExactCapacity(t *testing.T) {
	b := acquireTargetSetBuilder()
	defer releaseTargetSetBuilder(b)
	for i := range 100 {
		b.Add(FileTarget(Path(fmt.Sprintf("f%d", i))))
	}
	s := b.Freeze()
	if got := cap(s.Slice()); got != s.Len() {
		t.Errorf("frozen set capacity = %d, want exactly %d (no slack)", got, s.Len())
	}
}

func TestTargetSetZeroValue(t *testing.T) {
	var s TargetSet
	if s.Len() != 0 {
		t.Errorf("zero value Len() = %d, want 0", s.Len())
	}
	for range s.All() {
		t.Error("zero value All() yielded an element")
	}
	s2 := s.With(FileTarget("a"))
	if s2.Len() != 1 || s.Len() != 0 {
		t.Errorf("With on zero value: got %d/%d, want 1/0", s2.Len(), s.Len())
	}
}

func TestTargetSetWith(t *testing.T) {
	s := NewTargetSet(FileTarget("a"), DirTarget("d"))
	s2 := s.With(FileTarget("a"), FileTarget(""), FileTarget("rsp"), FileTarget("rsp"))
	want := []Target{FileTarget("a"), DirTarget("d"), FileTarget("rsp")}
	if !slices.Equal(s2.Slice(), want) {
		t.Errorf("With = %v, want %v", s2.Slice(), want)
	}
	// No additions returns the receiver unchanged.
	s3 := s.With(FileTarget("a"))
	if !slices.Equal(s3.Slice(), s.Slice()) {
		t.Errorf("no-op With = %v, want %v", s3.Slice(), s.Slice())
	}
	if got := cap(s2.Slice()); got != s2.Len() {
		t.Errorf("With result capacity = %d, want exactly %d", got, s2.Len())
	}
}

func TestCollectTargets(t *testing.T) {
	a := NewTargetSet(FileTarget("a"), DirTarget("d"))
	b := NewTargetSet(FileTarget("b"), FileTarget("a")) // "a" overlaps across seqs
	got := CollectTargets(a.All(), b.All())
	want := []Target{FileTarget("a"), DirTarget("d"), FileTarget("b")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("CollectTargets = %v, want %v", got.Slice(), want)
	}
}

// TestCollectTargetsFunc pins the contract that keep runs exactly once
// per distinct target, including for targets it rejects: a rejected
// duplicate must not trigger a second keep call (in the pipeline, keep
// performs a stat syscall).
func TestCollectTargetsFunc(t *testing.T) {
	seq := func(yield func(Target) bool) {
		for _, t := range []Target{
			FileTarget("keep1"),
			FileTarget("reject"),
			FileTarget("keep1"),  // dup of kept
			FileTarget("reject"), // dup of rejected: keep must not re-run
			FileTarget("keep2"),
			FileTarget(""), // zero-path: dropped before keep
		} {
			if !yield(t) {
				return
			}
		}
	}
	calls := map[Target]int{}
	got := CollectTargetsFunc(func(tt Target) bool {
		calls[tt]++
		return tt.Path() != "reject"
	}, seq)
	want := []Target{FileTarget("keep1"), FileTarget("keep2")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("CollectTargetsFunc = %v, want %v", got.Slice(), want)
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

func TestTargetSetUnion(t *testing.T) {
	a := NewTargetSet(FileTarget("a"), FileTarget("b"))
	b := NewTargetSet(FileTarget("b"), DirTarget("d"))
	c := NewTargetSet(FileTarget("a"))
	got := a.Union(b, c)
	want := []Target{FileTarget("a"), FileTarget("b"), DirTarget("d")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("Union = %v, want %v", got.Slice(), want)
	}
	// Nothing to add returns the receiver as-is.
	same := a.Union(NewTargetSet(), c)
	if !slices.Equal(same.Slice(), a.Slice()) {
		t.Errorf("no-op Union = %v, want %v", same.Slice(), a.Slice())
	}
	var zero TargetSet
	if got := zero.Union(a); !slices.Equal(got.Slice(), a.Slice()) {
		t.Errorf("zero.Union = %v, want %v", got.Slice(), a.Slice())
	}
}

func TestTargetSetAllEarlyBreak(t *testing.T) {
	s := NewTargetSet(FileTarget("a"), FileTarget("b"), FileTarget("c"))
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

func TestTargetSetBuilderAddSeq(t *testing.T) {
	src := NewTargetSet(FileTarget("a"), DirTarget("d"))
	b := acquireTargetSetBuilder()
	defer releaseTargetSetBuilder(b)
	b.Add(FileTarget("a"))
	if n := b.AddSeq(src.All()); n != 1 {
		t.Errorf("AddSeq added %d, want 1 (a is a duplicate)", n)
	}
}

// TestReleaseBuilderTiers pins the two-tier retention policy: a
// mid-tier builder (above the sync.Pool cap, within the large tier)
// parks in the bounded channel pool and is handed out again with its
// grown buffers; a builder above the large tier is dropped to the GC.
// Any acquired builder must be empty.
func TestReleaseBuilderTiers(t *testing.T) {
	// Drain the large tier so this test observes its own builder.
	for {
		select {
		case <-largeBuilderPool:
			continue
		default:
		}
		break
	}

	mid := acquireTargetSetBuilder()
	for i := range maxPooledBuilderCap + 100 {
		mid.Add(FileTarget(Path(fmt.Sprintf("f%d", i))))
	}
	midCap := cap(mid.order)
	releaseTargetSetBuilder(mid)
	got := acquireTargetSetBuilder()
	if got != mid {
		t.Error("mid-tier builder was not pooled in the large tier")
	}
	if got.Len() != 0 {
		t.Errorf("acquired builder not empty: %d entries", got.Len())
	}
	if cap(got.order) != midCap {
		t.Errorf("pooled builder lost its buffers: cap=%d want %d", cap(got.order), midCap)
	}
	releaseTargetSetBuilder(got)

	huge := &targetSetBuilder{order: make([]Target, 0, maxLargeBuilderCap+1)}
	releaseTargetSetBuilder(huge)
	// The large tier still holds only the mid builder; the huge one was
	// dropped rather than parked.
	first := acquireTargetSetBuilder()
	if first == huge {
		t.Error("builder above the large tier was pooled; want dropped")
	}
	releaseTargetSetBuilder(first)
}

// TestReleaseBuilderSeenDimension pins that pool tiering considers the
// seen map, not only the order slice: a collector that rejects many
// distinct targets truncates order but grows seen (rejects are
// remembered so keep is asked once per distinct target), and Go maps
// never shrink, so gating on cap(order) alone would park an oversized
// map in the small tier forever.
func TestReleaseBuilderSeenDimension(t *testing.T) {
	drain := func() {
		for {
			select {
			case <-largeBuilderPool:
			default:
				return
			}
		}
	}
	drain()

	mid := acquireTargetSetBuilder()
	for i := range maxPooledBuilderCap + 100 {
		mid.Add(FileTarget(Path(fmt.Sprintf("f%d", i))))
		mid.order = mid.order[:0] // reject, as CollectTargetsFunc does
	}
	if got := len(mid.seen); got != maxPooledBuilderCap+100 {
		t.Fatalf("test setup: seen len = %d, want %d", got, maxPooledBuilderCap+100)
	}
	releaseTargetSetBuilder(mid)
	select {
	case b := <-largeBuilderPool:
		if b != mid {
			t.Error("large tier holds a different builder")
		}
	default:
		t.Error("builder with mid-tier seen map was not parked in the large tier")
	}
	drain()

	huge := acquireTargetSetBuilder()
	for i := range maxLargeBuilderCap + 100 {
		huge.Add(FileTarget(Path(fmt.Sprintf("h%d", i))))
		huge.order = huge.order[:0]
	}
	releaseTargetSetBuilder(huge)
	select {
	case <-largeBuilderPool:
		t.Error("builder with over-tier seen map was pooled; want dropped")
	default:
	}
}

func TestFileTargetSet(t *testing.T) {
	got := FileTargetSet([]Path{"a.h", "", "b.h", "a.h"})
	want := []Target{FileTarget("a.h"), FileTarget("b.h")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("FileTargetSet = %v, want %v", got.Slice(), want)
	}
	if FileTargetSet(nil).Len() != 0 {
		t.Error("FileTargetSet(nil) not empty")
	}
	// Above the scan threshold the builder path must produce the same
	// result as the scan path, including dedup.
	big := make([]Path, 0, fileTargetSetScanMax*3)
	for i := range fileTargetSetScanMax * 3 {
		big = append(big, Path(fmt.Sprintf("f%d", i%(fileTargetSetScanMax*2))))
	}
	gotBig := FileTargetSet(big)
	if gotBig.Len() != fileTargetSetScanMax*2 {
		t.Errorf("large FileTargetSet Len = %d, want %d", gotBig.Len(), fileTargetSetScanMax*2)
	}
	for i, tt := range gotBig.Slice() {
		if want := FileTarget(Path(fmt.Sprintf("f%d", i))); tt != want {
			t.Errorf("large FileTargetSet[%d] = %v, want %v", i, tt, want)
			break
		}
	}
}

// TestCollectTargetsStealsOversizedBuilder pins the steal path: a
// collection grown past the large pool tier keeps its contents and
// immutability (later collections use fresh builders, never the stolen
// storage).
func TestCollectTargetsStealsOversizedBuilder(t *testing.T) {
	const n = maxLargeBuilderCap + 100
	seq := func(yield func(Target) bool) {
		for i := range n {
			if !yield(FileTarget(Path(fmt.Sprintf("f%d", i)))) {
				return
			}
		}
	}
	big := CollectTargets(seq)
	if big.Len() != n {
		t.Fatalf("Len = %d, want %d", big.Len(), n)
	}
	other := CollectTargets(seq)
	if other.Len() != n {
		t.Fatalf("second collection Len = %d, want %d", other.Len(), n)
	}
	for _, i := range []int{0, 1, n / 2, n - 1} {
		want := FileTarget(Path(fmt.Sprintf("f%d", i)))
		if got := big.Slice()[i]; got != want {
			t.Errorf("big[%d] = %v, want %v (stolen storage corrupted)", i, got, want)
		}
	}
}

func TestTargetSetBuilderPoolConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for pass := range 128 {
				b := acquireTargetSetBuilder()
				for i := range 32 {
					b.Add(FileTarget(Path(fmt.Sprintf("g%d/p%d/f%d", g, pass, i))))
				}
				s := b.Freeze()
				if s.Len() != 32 || b.Len() != 32 {
					t.Errorf("g%d p%d: set=%d builder=%d, want 32", g, pass, s.Len(), b.Len())
				}
				releaseTargetSetBuilder(b)
				if s.Len() != 32 {
					t.Errorf("g%d p%d: frozen set corrupted after release: %d", g, pass, s.Len())
				}
			}
		})
	}
	wg.Wait()
}
