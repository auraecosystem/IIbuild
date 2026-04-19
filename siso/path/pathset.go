// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import "sync"

// PathSet is an order-preserving set of Paths. Insertion is O(1)
// amortized; iteration is in insertion order.
//
// The zero value is ready to use. Empty paths (Path("")) are ignored
// on Add. Uniqueness is by exact Path value (case-sensitive); callers
// that need case-insensitive dedup (Windows) must lowercase before
// calling Add.
//
// PathSet exists because the build pipeline repeatedly concatenates
// []path.Path lists from multiple contributors and then has to dedup
// the result. Passing a PathSet through the pipeline makes uniqueness
// an invariant of the type: each contributor calls Add and the set
// preserves insertion order without a post-hoc dedup pass. It is the
// structural cure for the old uniquePathFiles/seen-map pattern.
type PathSet struct {
	seen  map[Path]struct{}
	order []Path
}

// NewPathSet returns an empty PathSet with capacity hints for its
// internal map and order slice. Pass 0 to accept the map default;
// when the approximate final size is known, sizing avoids regrows.
func NewPathSet(sizeHint int) *PathSet {
	return &PathSet{
		seen:  make(map[Path]struct{}, sizeHint),
		order: make([]Path, 0, sizeHint),
	}
}

// Add inserts p if not already present. Returns true when p was
// newly added, false when it was a duplicate or empty.
func (s *PathSet) Add(p Path) bool {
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

// AddAll adds each path in ps. Empty and duplicate paths are
// silently ignored. Returns the number of paths newly inserted.
func (s *PathSet) AddAll(ps []Path) int {
	n := 0
	for _, p := range ps {
		if s.Add(p) {
			n++
		}
	}
	return n
}

// Contains reports whether p is in the set without modifying it.
func (s *PathSet) Contains(p Path) bool {
	if s.seen == nil {
		return false
	}
	_, ok := s.seen[p]
	return ok
}

// Len reports the number of distinct paths in the set.
func (s *PathSet) Len() int {
	return len(s.order)
}

// Paths returns the paths in insertion order. The returned slice
// shares storage with the set; callers that retain it beyond the
// set's lifetime should copy.
func (s *PathSet) Paths() []Path {
	return s.order
}

// Reset clears the set, retaining internal capacity for reuse. Use
// this with pathSetPool to avoid reallocating the backing map and
// slice between calls.
//
// Any slice previously returned by Paths() must not be used after
// Reset; the underlying array is reused on subsequent Adds.
func (s *PathSet) Reset() {
	clear(s.seen)
	// Zero out the order slice elements before truncating so the GC
	// can reclaim the Path strings; otherwise the underlying array
	// pins them across pool reuse.
	clear(s.order)
	s.order = s.order[:0]
}

var pathSetPool = sync.Pool{
	New: func() any {
		return &PathSet{
			seen:  make(map[Path]struct{}, 1024),
			order: make([]Path, 0, 1024),
		}
	},
}

// AcquirePathSet returns a reusable PathSet from a global pool. The
// returned set is empty and ready to use. Call ReleasePathSet when
// done. The returned Paths() slice is owned by the pool; copy before
// releasing if the caller keeps it.
func AcquirePathSet() *PathSet {
	return pathSetPool.Get().(*PathSet)
}

// ReleasePathSet clears ps and returns it to the pool. Callers must
// not use ps or any slice returned by ps.Paths() afterward.
func ReleasePathSet(ps *PathSet) {
	if ps == nil {
		return
	}
	ps.Reset()
	pathSetPool.Put(ps)
}
