// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package artifact

import (
	"iter"
	"slices"
	"sync"

	"go.chromium.org/build/siso/path"
)

// Set is a frozen, insertion-ordered set of Artifacts. The zero
// value is the empty set.
//
// A Set is immutable after construction: it can be stored in
// fields and shared across goroutines with no ownership protocol.
// Uniqueness is a construction-time guarantee, so the set carries no
// membership map; its per-instance memory is the element slice alone.
// Identity is exact Artifact equality (canonical path plus kind);
// lookups that must treat a file and a directory artifact as one entry
// key on Artifact.Path instead.
type Set struct {
	order []Artifact
}

// NewSet returns a set of the given targets, dropping zero-path
// targets and duplicates while preserving first-occurrence order.
func NewSet(ts ...Artifact) Set {
	b := acquireBuilder()
	b.AddAll(ts)
	return finishSet(b)
}

// fileSetScanMax bounds the list size for which FileSet
// dedups by linear scan instead of a builder map: small lists (the
// common tool-inputs case) get exactly one allocation and no map.
const fileSetScanMax = 64

// FileSet returns a set of file artifacts for the given paths,
// dropping empties and duplicates while preserving first-occurrence
// order. It builds the set in one pass; prefer it over
// NewSet(Files(ps)...), which allocates the intermediate
// slice and always pays the builder map.
func FileSet(ps []path.Path) Set {
	if len(ps) == 0 {
		return Set{}
	}
	if len(ps) > fileSetScanMax {
		b := acquireBuilder()
		for _, p := range ps {
			b.Add(File(p))
		}
		return finishSet(b)
	}
	order := make([]Artifact, 0, len(ps))
	for _, p := range ps {
		t := File(p)
		if p == "" || slices.Contains(order, t) {
			continue
		}
		order = append(order, t)
	}
	if len(order) == 0 {
		return Set{}
	}
	return Set{order: order}
}

// finishSet freezes b's contents into a set and recycles b. A
// builder within the pooled tiers is frozen by copy so its buffers can
// return to a pool; a builder grown past the large tier would be
// dropped on release anyway, so the set steals its order slice instead
// of copying it and the builder is abandoned to the GC. The stolen
// slice keeps its append slack until the set is collected, the same
// transient footprint the copy would have left behind.
func finishSet(b *builder) Set {
	if cap(b.order) > maxLargeBuilderCap {
		return Set{order: slices.Clip(b.order)}
	}
	ts := b.Freeze()
	releaseBuilder(b)
	return ts
}

// Collect collects the sequences into one set, in order,
// dropping zero-path targets and duplicates. This is the collector for
// producer loops: write the loop as an iterator (or pass existing
// All() sequences) and the dedup machinery stays internal.
func Collect(seqs ...iter.Seq[Artifact]) Set {
	return CollectFunc(nil, seqs...)
}

// CollectFunc collects the sequences into one set, in order,
// asking keep exactly once per distinct target: duplicates and
// zero-path targets are dropped before keep runs, so a keep with side
// effects (a stat, a warning log) fires once even when sources
// overlap. A target keep rejects is remembered and never re-asked. A
// nil keep keeps everything.
func CollectFunc(keep func(Artifact) bool, seqs ...iter.Seq[Artifact]) Set {
	b := acquireBuilder()
	for _, seq := range seqs {
		for t := range seq {
			if !b.Add(t) {
				continue
			}
			if keep != nil && !keep(t) {
				// Drop the rejected target from the result order; it
				// stays in the seen set, so a duplicate is not re-asked.
				b.order = b.order[:len(b.order)-1]
			}
		}
	}
	return finishSet(b)
}

// Len reports the number of targets in the set.
func (s Set) Len() int {
	return len(s.order)
}

// All ranges over the targets in insertion order.
func (s Set) All() iter.Seq[Artifact] {
	return func(yield func(Artifact) bool) {
		for _, t := range s.order {
			if !yield(t) {
				return
			}
		}
	}
}

// Slice returns the targets in insertion order. The returned slice is
// the set's backing storage: callers must not mutate it. Intended for
// list-typed API boundaries (hashfs Entries/Flush); for iteration use
// All.
func (s Set) Slice() []Artifact {
	return s.order
}

// With returns a new set holding s plus the given targets, dropping
// zero-path targets and targets already in s. The receiver is
// unchanged. Sized exactly, so the result carries no slack capacity.
func (s Set) With(ts ...Artifact) Set {
	add := make([]Artifact, 0, len(ts))
	for _, t := range ts {
		if t.Path() == "" || slices.Contains(s.order, t) || slices.Contains(add, t) {
			continue
		}
		add = append(add, t)
	}
	if len(add) == 0 {
		return s
	}
	order := make([]Artifact, 0, len(s.order)+len(add))
	order = append(order, s.order...)
	order = append(order, add...)
	return Set{order: order}
}

// Union returns a set holding the receiver's targets followed by each
// other set's targets, first occurrence winning. Returns the receiver
// unchanged when the others add nothing.
func (s Set) Union(others ...Set) Set {
	extra := 0
	for _, o := range others {
		extra += o.Len()
	}
	if extra == 0 {
		return s
	}
	b := acquireBuilder()
	b.AddAll(s.order)
	added := 0
	for _, o := range others {
		added += b.AddAll(o.order)
	}
	if added == 0 {
		releaseBuilder(b)
		return s
	}
	return finishSet(b)
}

// builder accumulates unique targets and freezes them into a
// Set. It is package-internal: the public API is the combinators
// (NewSet, Collect, CollectFunc, Union, With), which
// keep the accumulate/freeze/release choreography internal, so external
// construction is combinator-only by construction. Inside the package it
// backs those combinators and the seen-set filtering role (Add and
// Contains, no Freeze). Not safe for concurrent use.
type builder struct {
	seen  map[Artifact]struct{}
	order []Artifact
}

// Add inserts t if it is not already present. Returns false for a
// duplicate or a zero-path target.
func (b *builder) Add(t Artifact) bool {
	if t.Path() == "" {
		return false
	}
	if b.seen == nil {
		b.seen = make(map[Artifact]struct{})
	}
	if _, ok := b.seen[t]; ok {
		return false
	}
	b.seen[t] = struct{}{}
	b.order = append(b.order, t)
	return true
}

// AddAll adds each target, returning the number newly inserted.
func (b *builder) AddAll(ts []Artifact) int {
	n := 0
	for _, t := range ts {
		if b.Add(t) {
			n++
		}
	}
	return n
}

// AddSeq adds each target from the sequence, returning the number
// newly inserted.
func (b *builder) AddSeq(ts iter.Seq[Artifact]) int {
	n := 0
	for t := range ts {
		if b.Add(t) {
			n++
		}
	}
	return n
}

// Contains reports whether t was added.
func (b *builder) Contains(t Artifact) bool {
	_, ok := b.seen[t]
	return ok
}

// Len reports the number of distinct targets added.
func (b *builder) Len() int {
	return len(b.order)
}

// Freeze returns the accumulated targets as an immutable Set.
// The set's storage is an exact-size copy, so it carries no builder
// slack and stays valid after the builder is reset or released. The
// builder remains usable and keeps its contents.
func (b *builder) Freeze() Set {
	if len(b.order) == 0 {
		return Set{}
	}
	order := make([]Artifact, len(b.order))
	copy(order, b.order)
	return Set{order: order}
}

// Reset clears the builder, retaining capacity for reuse.
func (b *builder) Reset() {
	clear(b.seen)
	b.order = b.order[:0]
}

// Builder pooling is two-tiered by retained capacity, bounding two
// opposite failure modes: Go maps never shrink, so an unbounded pool
// converges every builder toward the largest step ever seen (multi-GB
// peak RSS on a chrome build), while dropping everything above a small
// cap makes every large step re-allocate its builder (multi-GB
// alloc_space).
//
//   - cap <= maxPooledBuilderCap: sync.Pool (unbounded count, small
//     per-entry memory; GC trims idle entries).
//   - cap <= maxLargeBuilderCap: a bounded channel pool. sync.Pool is
//     the wrong home for multi-MB buffers (entries die at GC and the
//     pre-grown memory churns); the channel holds a fixed number of
//     workhorse builders for large steps, retaining at most
//     largeBuilderPoolSize x ~5 MB.
//   - above maxLargeBuilderCap: dropped to the GC.
const (
	maxPooledBuilderCap  = 4096
	maxLargeBuilderCap   = 65536
	largeBuilderPoolSize = 8
)

var (
	builderPool = sync.Pool{
		New: func() any { return &builder{} },
	}
	largeBuilderPool = make(chan *builder, largeBuilderPoolSize)
)

// acquireBuilder returns an empty builder from the pools,
// preferring a pooled large-tier builder so big collections reuse
// grown buffers. Pair with releaseBuilder.
func acquireBuilder() *builder {
	select {
	case b := <-largeBuilderPool:
		return b
	default:
	}
	return builderPool.Get().(*builder)
}

// releaseBuilder resets b and returns it to the pool, unless
// its retained capacity exceeds the large tier, in which case it is
// left to the GC. Callers must not use b afterward; Sets frozen
// from b remain valid.
func releaseBuilder(b *builder) {
	if b == nil {
		return
	}
	// Tier on both retained dimensions: a collector that rejects many
	// distinct targets truncates order but grows seen (rejects are
	// remembered so keep runs once per distinct target), and Go maps
	// never shrink, so cap(order) alone would park an oversized map in
	// the small tier. len(seen) is read before Reset clears it.
	n := max(cap(b.order), len(b.seen))
	if n > maxLargeBuilderCap {
		return
	}
	b.Reset()
	if n <= maxPooledBuilderCap {
		builderPool.Put(b)
		return
	}
	select {
	case largeBuilderPool <- b:
	default:
		// The large tier is full; drop to the GC.
	}
}
