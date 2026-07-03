// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package artifact

import (
	"iter"
	"slices"
	"sync"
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
	defer releaseBuilder(b)
	b.AddAll(ts)
	return b.Freeze()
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
	defer releaseBuilder(b)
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
	return b.Freeze()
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
	defer releaseBuilder(b)
	b.AddAll(s.order)
	added := 0
	for _, o := range others {
		added += b.AddAll(o.order)
	}
	if added == 0 {
		return s
	}
	return b.Freeze()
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

// maxPooledBuilderCap bounds the capacity a builder may retain in the
// pool. A builder inflated by an outlier step (tens of thousands of
// expanded inputs) is dropped to the GC on release instead of parking
// its buckets in the pool forever; Go maps never shrink, so without
// the cap every pooled builder converges toward the largest step ever
// seen (measured as a +1.1 GB peak RSS regression on chrome when the
// predecessor type pooled unconditionally).
const maxPooledBuilderCap = 4096

var builderPool = sync.Pool{
	New: func() any { return &builder{} },
}

// acquireBuilder returns an empty builder from a global pool.
// Pair with releaseBuilder.
func acquireBuilder() *builder {
	return builderPool.Get().(*builder)
}

// releaseBuilder resets b and returns it to the pool, unless
// its retained capacity exceeds maxPooledBuilderCap, in which case it
// is left to the GC. Callers must not use b afterward; Sets
// frozen from b remain valid.
func releaseBuilder(b *builder) {
	if b == nil || cap(b.order) > maxPooledBuilderCap {
		return
	}
	b.Reset()
	builderPool.Put(b)
}
