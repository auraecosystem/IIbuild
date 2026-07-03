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

	mid := acquireBuilder()
	for i := range maxPooledBuilderCap + 100 {
		mid.Add(File(path.Path(fmt.Sprintf("f%d", i))))
	}
	midCap := cap(mid.order)
	releaseBuilder(mid)
	got := acquireBuilder()
	if got != mid {
		t.Error("mid-tier builder was not pooled in the large tier")
	}
	if got.Len() != 0 {
		t.Errorf("acquired builder not empty: %d entries", got.Len())
	}
	if cap(got.order) != midCap {
		t.Errorf("pooled builder lost its buffers: cap=%d want %d", cap(got.order), midCap)
	}
	releaseBuilder(got)

	huge := &builder{order: make([]Artifact, 0, maxLargeBuilderCap+1)}
	releaseBuilder(huge)
	// The large tier still holds only the mid builder; the huge one was
	// dropped rather than parked.
	first := acquireBuilder()
	if first == huge {
		t.Error("builder above the large tier was pooled; want dropped")
	}
	releaseBuilder(first)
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

	mid := acquireBuilder()
	for i := range maxPooledBuilderCap + 100 {
		mid.Add(File(path.Path(fmt.Sprintf("f%d", i))))
		mid.order = mid.order[:0] // reject, as CollectFunc does
	}
	if got := len(mid.seen); got != maxPooledBuilderCap+100 {
		t.Fatalf("test setup: seen len = %d, want %d", got, maxPooledBuilderCap+100)
	}
	releaseBuilder(mid)
	select {
	case b := <-largeBuilderPool:
		if b != mid {
			t.Error("large tier holds a different builder")
		}
	default:
		t.Error("builder with mid-tier seen map was not parked in the large tier")
	}
	drain()

	huge := acquireBuilder()
	for i := range maxLargeBuilderCap + 100 {
		huge.Add(File(path.Path(fmt.Sprintf("h%d", i))))
		huge.order = huge.order[:0]
	}
	releaseBuilder(huge)
	select {
	case <-largeBuilderPool:
		t.Error("builder with over-tier seen map was pooled; want dropped")
	default:
	}
}

func TestFileSet(t *testing.T) {
	got := FileSet([]path.Path{"a.h", "", "b.h", "a.h"})
	want := []Artifact{File("a.h"), File("b.h")}
	if !slices.Equal(got.Slice(), want) {
		t.Errorf("FileSet = %v, want %v", got.Slice(), want)
	}
	if FileSet(nil).Len() != 0 {
		t.Error("FileSet(nil) not empty")
	}
	// Above the scan threshold the builder path must produce the same
	// result as the scan path, including dedup.
	big := make([]path.Path, 0, fileSetScanMax*3)
	for i := range fileSetScanMax * 3 {
		big = append(big, path.Path(fmt.Sprintf("f%d", i%(fileSetScanMax*2))))
	}
	gotBig := FileSet(big)
	if gotBig.Len() != fileSetScanMax*2 {
		t.Errorf("large FileSet Len = %d, want %d", gotBig.Len(), fileSetScanMax*2)
	}
	for i, tt := range gotBig.Slice() {
		if want := File(path.Path(fmt.Sprintf("f%d", i))); tt != want {
			t.Errorf("large FileSet[%d] = %v, want %v", i, tt, want)
			break
		}
	}
}

// TestCollectStealsOversizedBuilder pins the steal path: a
// collection grown past the large pool tier keeps its contents and
// immutability (later collections use fresh builders, never the stolen
// storage).
func TestCollectStealsOversizedBuilder(t *testing.T) {
	const n = maxLargeBuilderCap + 100
	seq := func(yield func(Artifact) bool) {
		for i := range n {
			if !yield(File(path.Path(fmt.Sprintf("f%d", i)))) {
				return
			}
		}
	}
	big := Collect(seq)
	if big.Len() != n {
		t.Fatalf("Len = %d, want %d", big.Len(), n)
	}
	other := Collect(seq)
	if other.Len() != n {
		t.Fatalf("second collection Len = %d, want %d", other.Len(), n)
	}
	for _, i := range []int{0, 1, n / 2, n - 1} {
		want := File(path.Path(fmt.Sprintf("f%d", i)))
		if got := big.Slice()[i]; got != want {
			t.Errorf("big[%d] = %v, want %v (stolen storage corrupted)", i, got, want)
		}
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
