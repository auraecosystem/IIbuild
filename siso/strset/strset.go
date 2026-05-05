// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package strset provides an order-preserving set keyed on string.
//
// It mirrors path.SetBuilder's API for callers that need the same dedup
// pattern on plain strings: command-line argument lists, preprocessor
// macro values, IDE analysis tokens. Use path.SetBuilder when the elements
// are path.Path; use strset.Set otherwise.
package strset

import "sync"

// Set is an order-preserving set of strings. Insertion is O(1)
// amortized; iteration is in insertion order.
//
// The zero value is ready to use. Empty strings are ignored on Add.
// Uniqueness is by exact string value (case-sensitive).
type Set struct {
	seen  map[string]struct{}
	order []string
}

// New returns an empty Set with capacity hints for its internal map
// and order slice. Pass 0 to accept the map default; when the
// approximate final size is known, sizing avoids regrows.
func New(sizeHint int) *Set {
	return &Set{
		seen:  make(map[string]struct{}, sizeHint),
		order: make([]string, 0, sizeHint),
	}
}

// Add inserts s if not already present. Returns true when s was newly
// added, false when it was a duplicate or empty.
func (s *Set) Add(x string) bool {
	if x == "" {
		return false
	}
	if s.seen == nil {
		s.seen = make(map[string]struct{})
	}
	if _, ok := s.seen[x]; ok {
		return false
	}
	s.seen[x] = struct{}{}
	s.order = append(s.order, x)
	return true
}

// AddAll adds each string in xs. Empty and duplicate strings are
// silently ignored. Returns the number of strings newly inserted.
func (s *Set) AddAll(xs []string) int {
	n := 0
	for _, x := range xs {
		if s.Add(x) {
			n++
		}
	}
	return n
}

// Contains reports whether x is in the set without modifying it.
func (s *Set) Contains(x string) bool {
	if s.seen == nil {
		return false
	}
	_, ok := s.seen[x]
	return ok
}

// Len reports the number of distinct strings in the set.
func (s *Set) Len() int {
	return len(s.order)
}

// All returns the strings in insertion order. The returned slice
// shares storage with the set; callers that retain it beyond the
// set's lifetime should copy.
func (s *Set) All() []string {
	return s.order
}

// Reset clears the set, retaining internal capacity for reuse. Use
// this with the pool to avoid reallocating the backing map and slice
// between calls.
//
// Any slice previously returned by All() must not be used after
// Reset; the underlying array is reused on subsequent Adds.
func (s *Set) Reset() {
	clear(s.seen)
	// Zero out the order slice elements before truncating so the GC
	// can reclaim the strings; otherwise the underlying array pins
	// them across pool reuse.
	clear(s.order)
	s.order = s.order[:0]
}

var pool = sync.Pool{
	New: func() any {
		return &Set{
			seen:  make(map[string]struct{}, 256),
			order: make([]string, 0, 256),
		}
	},
}

// Acquire returns a reusable Set from a global pool. The returned
// set is empty and ready to use. Call Release when done. The All()
// slice is owned by the pool; copy before releasing if the caller
// keeps it.
func Acquire() *Set {
	return pool.Get().(*Set)
}

// Release clears s and returns it to the pool. Callers must not use
// s or any slice returned by s.All() afterward.
func Release(s *Set) {
	if s == nil {
		return
	}
	s.Reset()
	pool.Put(s)
}
