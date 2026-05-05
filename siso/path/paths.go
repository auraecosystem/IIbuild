// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import (
	"iter"
	"slices"
)

// Set is an immutable, deduplicated, order-preserving list of Path.
//
// The zero value is the empty list and is ready to use.
//
// Set is intentionally opaque: there is no exported way to construct
// one outside this package without going through a constructor that
// preserves the uniqueness invariant. Once constructed, a Set value
// cannot be mutated. It is safe to share across goroutines and across
// shallow struct copies (e.g. execute.Cmd.Clone).
//
// Use SetBuilder for building lists incrementally; call SetBuilder.Build to
// seal the builder into an immutable Set.
type Set struct {
	// s is unexported so callers cannot append duplicates into a
	// constructed Set. The slice is never mutated after construction.
	s []Path
}

// SetOf returns a Set containing the given paths, deduplicated and
// in insertion order. Empty paths are skipped. Useful for tests and
// short literal lists; for larger constructions prefer SetBuilder.
func SetOf(ps ...Path) Set {
	if len(ps) == 0 {
		return Set{}
	}
	return SetFromSlice(ps)
}

// SetFromUniqueSlice wraps ps as a Set without checking
// uniqueness or filtering empties. The caller asserts ps contains
// no duplicates and no empty paths. The result shares storage with
// ps; the caller must not mutate ps after handing it off. Use this
// at sites where a filter or map iteration already produces a
// unique list and a defensive SetFromSlice would just re-walk
// the same data. If unsure, use SetFromSlice.
func SetFromUniqueSlice(ps []Path) Set {
	if len(ps) == 0 {
		return Set{}
	}
	return Set{s: ps}
}

// SetFromSlice copies ps into a new Set, deduplicating in
// insertion order. Empty paths are skipped. The input slice is not
// retained; subsequent mutation of ps does not affect the result.
func SetFromSlice(ps []Path) Set {
	if len(ps) == 0 {
		return Set{}
	}
	seen := make(map[Path]struct{}, len(ps))
	out := make([]Path, 0, len(ps))
	for _, p := range ps {
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return Set{s: out}
}

// SetFromStrings normalizes each string via New and returns the
// deduplicated, order-preserving Set. Empty results (after
// normalization) are skipped. Use this for input from outside the
// codebase (Starlark, scandeps, user-typed includes); for already-
// clean strings prefer SetFromCleanStrings.
func SetFromStrings(ss []string) Set {
	if len(ss) == 0 {
		return Set{}
	}
	seen := make(map[Path]struct{}, len(ss))
	out := make([]Path, 0, len(ss))
	for _, s := range ss {
		p := New(s)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return Set{s: out}
}

// SetFromCleanStrings returns a Set from a slice of already-clean
// strings (asserts each element is forward-slash-separated and clean).
// The result is deduplicated and in insertion order. If unsure of
// cleanliness, use SetFromStrings.
func SetFromCleanStrings(ss []string) Set {
	if len(ss) == 0 {
		return Set{}
	}
	seen := make(map[Path]struct{}, len(ss))
	out := make([]Path, 0, len(ss))
	for _, s := range ss {
		if s == "" {
			continue
		}
		p := Path(s)
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return Set{s: out}
}

// Build returns an immutable Set containing the set's paths in
// insertion order. The SetBuilder itself remains usable; further Add
// calls do not affect the returned Set.
func (s *SetBuilder) Build() Set {
	if s == nil || len(s.order) == 0 {
		return Set{}
	}
	return Set{s: slices.Clone(s.order)}
}

// Len reports the number of paths.
func (p Set) Len() int { return len(p.s) }

// IsEmpty reports whether p contains no paths.
func (p Set) IsEmpty() bool { return len(p.s) == 0 }

// At returns the i-th path. It panics if i is out of range, matching
// slice indexing semantics; callers should check Len first.
func (p Set) At(i int) Path { return p.s[i] }

// All returns an iterator over the paths in insertion order. Use with
// Go 1.23+ range-over-func:
//
//	for x := range p.All() {
//	    ...
//	}
func (p Set) All() iter.Seq[Path] {
	return func(yield func(Path) bool) {
		for _, x := range p.s {
			if !yield(x) {
				return
			}
		}
	}
}

// Contains reports whether p includes q. O(n); appropriate for the
// small lists this type holds. For repeated membership checks on
// large lists, build a SetBuilder instead.
func (p Set) Contains(q Path) bool {
	return slices.Contains(p.s, q)
}

// Strings returns the paths as a slice of strings. The returned
// slice is freshly allocated; callers may mutate it.
func (p Set) Strings() []string {
	if len(p.s) == 0 {
		return nil
	}
	out := make([]string, len(p.s))
	for i, x := range p.s {
		out[i] = string(x)
	}
	return out
}

// Slice returns the underlying slice for use with APIs that require a
// []Path. The returned slice shares storage with the Set and MUST
// NOT be mutated; doing so breaks the uniqueness invariant for any
// Set value sharing the storage. Use this only at boundaries to
// legacy []Path APIs (hashFS, merkletree, REAPI proto building).
func (p Set) Slice() []Path {
	return p.s
}

// Concat returns a Set containing p's elements followed by the
// elements of q that are not already in p. Both inputs are unique
// by type; only the cross-set overlap is checked. Returns p (or q)
// unchanged when one side is empty, and returns p unchanged when
// q is fully contained in p. The receivers are not modified.
//
// Use this in place of p.With(q.Slice()...) when concatenating two
// Set; the variadic spread pays an extra dedup pass over q
// because With cannot rely on the caller's uniqueness invariant.
func (p Set) Concat(q Set) Set {
	if q.Len() == 0 {
		return p
	}
	if p.Len() == 0 {
		return q
	}
	add := 0
	for _, e := range q.s {
		if !p.Contains(e) {
			add++
		}
	}
	if add == 0 {
		return p
	}
	out := make([]Path, len(p.s), len(p.s)+add)
	copy(out, p.s)
	seen := make(map[Path]struct{}, len(p.s)+add)
	for _, x := range p.s {
		seen[x] = struct{}{}
	}
	for _, e := range q.s {
		if _, ok := seen[e]; ok {
			continue
		}
		seen[e] = struct{}{}
		out = append(out, e)
	}
	return Set{s: out}
}

// With returns a Set containing p's elements followed by extras.
// Empty extras and extras already present are skipped. The receiver
// is not modified.
func (p Set) With(extras ...Path) Set {
	if len(extras) == 0 {
		return p
	}
	// Fast path: if no extras would actually be added, return p unchanged.
	add := 0
	for _, e := range extras {
		if e == "" {
			continue
		}
		if !p.Contains(e) {
			add++
		}
	}
	if add == 0 {
		return p
	}
	out := make([]Path, len(p.s), len(p.s)+add)
	copy(out, p.s)
	seen := make(map[Path]struct{}, len(p.s)+add)
	for _, x := range p.s {
		seen[x] = struct{}{}
	}
	for _, e := range extras {
		if e == "" {
			continue
		}
		if _, ok := seen[e]; ok {
			continue
		}
		seen[e] = struct{}{}
		out = append(out, e)
	}
	return Set{s: out}
}
