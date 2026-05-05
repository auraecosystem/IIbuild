// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import "sync"

// SetBuilder is an order-preserving set of Set. Insertion is O(1)
// amortized; iteration is in insertion order.
//
// The zero value is ready to use. Empty paths (Path("")) are ignored
// on Add. Uniqueness is by exact Path value (case-sensitive); callers
// that need case-insensitive dedup (Windows) must lowercase before
// calling Add.
//
// SetBuilder exists because the build pipeline repeatedly concatenates
// []path.Path lists from multiple contributors and then has to dedup
// the result. Passing a SetBuilder through the pipeline makes uniqueness
// an invariant of the type: each contributor calls Add and the set
// preserves insertion order without a post-hoc dedup pass. It is the
// structural cure for the old uniquePathFiles/seen-map pattern.
type SetBuilder struct {
	seen  map[Path]struct{}
	order []Path
}

// Add inserts p if not already present. Returns true when p was
// newly added, false when it was a duplicate or empty.
func (s *SetBuilder) Add(p Path) bool {
	if p == "" {
		return false
	}
	if s.seen == nil {
		s.seen = make(map[Path]struct{})
	}
	if _, ok := s.seen[p]; ok {
		return false
	}
	s.seen[p] = struct{}{}
	s.order = append(s.order, p)
	return true
}

// Merge adds every path from other into s. Returns the number of
// paths newly inserted (i.e. paths in other not already in s).
//
// Use this for type-aware concatenation: callers pass a Set
// directly without unwrapping it to a slice. For raw []Path, see
// MergeSlice.
func (s *SetBuilder) Merge(other Set) int {
	n := 0
	for p := range other.All() {
		if s.Add(p) {
			n++
		}
	}
	return n
}

// MergeSlice adds each path in ps. Empty and duplicate paths are
// silently ignored. Returns the number of paths newly inserted.
//
// Prefer Merge when the caller already holds a Set.
func (s *SetBuilder) MergeSlice(ps []Path) int {
	n := 0
	for _, p := range ps {
		if s.Add(p) {
			n++
		}
	}
	return n
}

// Contains reports whether p is in the set without modifying it.
func (s *SetBuilder) Contains(p Path) bool {
	if s.seen == nil {
		return false
	}
	_, ok := s.seen[p]
	return ok
}

// Len reports the number of distinct paths in the set.
func (s *SetBuilder) Len() int {
	return len(s.order)
}

// Set returns the paths in insertion order. The returned slice
// shares storage with the set; callers that retain it beyond the
// set's lifetime should copy.
func (s *SetBuilder) Slice() []Path {
	return s.order
}

// Clone returns a fresh SetBuilder containing the same paths in the
// same insertion order. The clone is pool-acquired and independent
// of the receiver; release it with ReleaseSetBuilder when done.
//
// Use this for "fork visited state" patterns where a subroutine
// needs to track its own additional visits without polluting the
// caller's set. The receiver is not modified.
func (s *SetBuilder) Clone() *SetBuilder {
	out := AcquireSetBuilder()
	if s == nil || len(s.order) == 0 {
		return out
	}
	for _, p := range s.order {
		out.seen[p] = struct{}{}
		out.order = append(out.order, p)
	}
	return out
}

// Reset clears the set, retaining internal capacity for reuse. Use
// this with setBuilderPool to avoid reallocating the backing map and
// slice between calls.
//
// Any slice previously returned by Set() must not be used after
// Reset; the underlying array is reused on subsequent Adds.
func (s *SetBuilder) Reset() {
	clear(s.seen)
	// Zero out the order slice elements before truncating so the GC
	// can reclaim the Path strings; otherwise the underlying array
	// pins them across pool reuse.
	clear(s.order)
	s.order = s.order[:0]
}

var setBuilderPool = sync.Pool{
	New: func() any {
		return &SetBuilder{
			seen:  make(map[Path]struct{}, 1024),
			order: make([]Path, 0, 1024),
		}
	},
}

// AcquireSetBuilder returns a reusable SetBuilder from a global pool. The
// returned set is empty and ready to use. Call ReleaseSetBuilder when
// done. The returned Set() slice is owned by the pool; copy before
// releasing if the caller keeps it.
func AcquireSetBuilder() *SetBuilder {
	return setBuilderPool.Get().(*SetBuilder)
}

// ReleaseSetBuilder clears ps and returns it to the pool. Callers must
// not use ps or any slice returned by ps.Slice() afterward.
func ReleaseSetBuilder(ps *SetBuilder) {
	if ps == nil {
		return
	}
	ps.Reset()
	setBuilderPool.Put(ps)
}
