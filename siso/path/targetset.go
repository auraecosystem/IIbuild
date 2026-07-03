// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import (
	"iter"
	"slices"
	"sync"
)

// TargetSet is a frozen, insertion-ordered set of Targets. The zero
// value is the empty set.
//
// A TargetSet is immutable after construction: it can be stored in
// fields and shared across goroutines with no ownership protocol.
// Uniqueness is a construction-time guarantee, so the set carries no
// membership map; its per-instance memory is the element slice alone.
// Identity is exact Target equality (canonical path plus kind);
// lookups that must treat a file and a directory target as one entry
// key on Target.Path instead.
type TargetSet struct {
	order []Target
}

// NewTargetSet returns a set of the given targets, dropping zero-path
// targets and duplicates while preserving first-occurrence order.
func NewTargetSet(ts ...Target) TargetSet {
	b := acquireTargetSetBuilder()
	b.AddAll(ts)
	return finishTargetSet(b)
}

// fileTargetSetScanMax bounds the list size for which FileTargetSet
// dedups by linear scan instead of a builder map: small lists (the
// common tool-inputs case) get exactly one allocation and no map.
const fileTargetSetScanMax = 64

// FileTargetSet returns a set of file targets for the given paths,
// dropping empties and duplicates while preserving first-occurrence
// order. It builds the set in one pass; prefer it over
// NewTargetSet(FileTargets(ps)...), which allocates the intermediate
// slice and always pays the builder map.
func FileTargetSet(ps []Path) TargetSet {
	if len(ps) == 0 {
		return TargetSet{}
	}
	if len(ps) > fileTargetSetScanMax {
		b := acquireTargetSetBuilder()
		for _, p := range ps {
			b.Add(FileTarget(p))
		}
		return finishTargetSet(b)
	}
	order := make([]Target, 0, len(ps))
	for _, p := range ps {
		t := FileTarget(p)
		if p == "" || slices.Contains(order, t) {
			continue
		}
		order = append(order, t)
	}
	if len(order) == 0 {
		return TargetSet{}
	}
	return TargetSet{order: order}
}

// finishTargetSet freezes b's contents into a set and recycles b. A
// builder within the pooled tiers is frozen by copy so its buffers can
// return to a pool; a builder grown past the large tier would be
// dropped on release anyway, so the set steals its order slice instead
// of copying it and the builder is abandoned to the GC. The stolen
// slice keeps its append slack until the set is collected, the same
// transient footprint the copy would have left behind.
func finishTargetSet(b *targetSetBuilder) TargetSet {
	if cap(b.order) > maxLargeBuilderCap {
		return TargetSet{order: slices.Clip(b.order)}
	}
	ts := b.Freeze()
	releaseTargetSetBuilder(b)
	return ts
}

// CollectTargets collects the sequences into one set, in order,
// dropping zero-path targets and duplicates. This is the collector for
// producer loops: write the loop as an iterator (or pass existing
// All() sequences) and the dedup machinery stays internal.
func CollectTargets(seqs ...iter.Seq[Target]) TargetSet {
	return CollectTargetsFunc(nil, seqs...)
}

// CollectTargetsFunc collects the sequences into one set, in order,
// asking keep exactly once per distinct target: duplicates and
// zero-path targets are dropped before keep runs, so a keep with side
// effects (a stat, a warning log) fires once even when sources
// overlap. A target keep rejects is remembered and never re-asked. A
// nil keep keeps everything.
func CollectTargetsFunc(keep func(Target) bool, seqs ...iter.Seq[Target]) TargetSet {
	b := acquireTargetSetBuilder()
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
	return finishTargetSet(b)
}

// Len reports the number of targets in the set.
func (s TargetSet) Len() int {
	return len(s.order)
}

// All ranges over the targets in insertion order.
func (s TargetSet) All() iter.Seq[Target] {
	return func(yield func(Target) bool) {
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
func (s TargetSet) Slice() []Target {
	return s.order
}

// With returns a new set holding s plus the given targets, dropping
// zero-path targets and targets already in s. The receiver is
// unchanged. Sized exactly, so the result carries no slack capacity.
func (s TargetSet) With(ts ...Target) TargetSet {
	add := make([]Target, 0, len(ts))
	for _, t := range ts {
		if t.Path() == "" || slices.Contains(s.order, t) || slices.Contains(add, t) {
			continue
		}
		add = append(add, t)
	}
	if len(add) == 0 {
		return s
	}
	order := make([]Target, 0, len(s.order)+len(add))
	order = append(order, s.order...)
	order = append(order, add...)
	return TargetSet{order: order}
}

// Union returns a set holding the receiver's targets followed by each
// other set's targets, first occurrence winning. Returns the receiver
// unchanged when the others add nothing.
func (s TargetSet) Union(others ...TargetSet) TargetSet {
	extra := 0
	for _, o := range others {
		extra += o.Len()
	}
	if extra == 0 {
		return s
	}
	b := acquireTargetSetBuilder()
	b.AddAll(s.order)
	added := 0
	for _, o := range others {
		added += b.AddAll(o.order)
	}
	if added == 0 {
		releaseTargetSetBuilder(b)
		return s
	}
	return finishTargetSet(b)
}

// targetSetBuilder accumulates unique targets and freezes them into a
// TargetSet. It is package-internal: the public API is the combinators
// (NewTargetSet, CollectTargets, CollectTargetsFunc, Union, With), which
// keep the accumulate/freeze/release choreography internal, so external
// construction is combinator-only by construction. Inside the package it
// backs those combinators and the seen-set filtering role (Add and
// Contains, no Freeze). Not safe for concurrent use.
type targetSetBuilder struct {
	seen  map[Target]struct{}
	order []Target
}

// Add inserts t if it is not already present. Returns false for a
// duplicate or a zero-path target.
func (b *targetSetBuilder) Add(t Target) bool {
	if t.Path() == "" {
		return false
	}
	if b.seen == nil {
		b.seen = make(map[Target]struct{})
	}
	if _, ok := b.seen[t]; ok {
		return false
	}
	b.seen[t] = struct{}{}
	b.order = append(b.order, t)
	return true
}

// AddAll adds each target, returning the number newly inserted.
func (b *targetSetBuilder) AddAll(ts []Target) int {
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
func (b *targetSetBuilder) AddSeq(ts iter.Seq[Target]) int {
	n := 0
	for t := range ts {
		if b.Add(t) {
			n++
		}
	}
	return n
}

// Contains reports whether t was added.
func (b *targetSetBuilder) Contains(t Target) bool {
	_, ok := b.seen[t]
	return ok
}

// Len reports the number of distinct targets added.
func (b *targetSetBuilder) Len() int {
	return len(b.order)
}

// Freeze returns the accumulated targets as an immutable TargetSet.
// The set's storage is an exact-size copy, so it carries no builder
// slack and stays valid after the builder is reset or released. The
// builder remains usable and keeps its contents.
func (b *targetSetBuilder) Freeze() TargetSet {
	if len(b.order) == 0 {
		return TargetSet{}
	}
	order := make([]Target, len(b.order))
	copy(order, b.order)
	return TargetSet{order: order}
}

// Reset clears the builder, retaining capacity for reuse.
func (b *targetSetBuilder) Reset() {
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
	targetSetBuilderPool = sync.Pool{
		New: func() any { return &targetSetBuilder{} },
	}
	largeBuilderPool = make(chan *targetSetBuilder, largeBuilderPoolSize)
)

// acquireTargetSetBuilder returns an empty builder from the pools,
// preferring a pooled large-tier builder so big collections reuse
// grown buffers. Pair with releaseTargetSetBuilder.
func acquireTargetSetBuilder() *targetSetBuilder {
	select {
	case b := <-largeBuilderPool:
		return b
	default:
	}
	return targetSetBuilderPool.Get().(*targetSetBuilder)
}

// releaseTargetSetBuilder resets b and returns it to the pool, unless
// its retained capacity exceeds the large tier, in which case it is
// left to the GC. Callers must not use b afterward; TargetSets frozen
// from b remain valid.
func releaseTargetSetBuilder(b *targetSetBuilder) {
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
		targetSetBuilderPool.Put(b)
		return
	}
	select {
	case largeBuilderPool <- b:
	default:
		// The large tier is full; drop to the GC.
	}
}
