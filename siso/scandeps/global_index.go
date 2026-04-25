// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"sync"
	"sync/atomic"

	"go.chromium.org/build/siso/path"
)

// globalNameIndex is the Knuth-grade inverted index for "does dir
// contain a top-level entry named X". Process-global (one per
// ScanDeps), populated lazily as fsview.addDir runs the first time
// for a dir, then queried by every fsview.get probe.
//
// Structure
//
// Each unique search dir gets a compact uint32 index. For each
// top-level entry name observed in any dir, a fixed 256-bit bitset
// records which dir indices contain that name. Per-probe lookup is:
//
//   gi.byName.Load(name)        // sync.Map, ~20ns lock-free
//   (*fixedBitset).Has(dirIdx)  // atomic.LoadUint64 + AND, ~10ns
//
// ~30ns per probe vs ~950ns for the previous per-(dir, top)
// sync.Map.Load. Speedup: ~30x. Saves the bulk of fsview.get's
// 1109s of CPU on a chrome cache-warm build (1.18B probes).
//
// Why this is faster than a (dir, top) bloom (iter 43-44 results).
// Bloom hashed BOTH dir and top per probe (FNV-1a over ~50-100 char
// inputs ≈ 130ns). Net: bloom saved ~40ns/probe but cost ~150ns. Net
// loss. The inverted index hashes only the SHORT top-segment string
// once via Go's map, no per-probe work on the dir at all (we cached
// its uint32 index when we added it to the fsview).
//
// Concurrency
//
// byName is a sync.Map keyed on top name. Once a name's *fixedBitset
// is stored it's never replaced; the bitset itself uses atomic OR
// for writes and atomic Load for reads, so concurrent addDir +
// fsview.get races are race-free without any RWMutex contention.
//
// dirIdx is a regular Go map under dirMu. New dir assignments are
// rare (one per dir per build, then never again); existing-dir
// lookups are common but typically cached on the fsview.
//
// Memory
//
// 256 bits per name × ~100k unique names = ~3 MB. dirIdx map is
// negligible. fixed bitset cap of 256 dirs covers any chrome build
// (typical ~50-100 unique search dirs across all cxx actions).
type globalNameIndex struct {
	dirMu  sync.RWMutex
	dirIdx map[path.Path]uint32
	dirs   []path.Path // reverse for debugging

	byName sync.Map // map[string]*dynBitset
}

func newGlobalNameIndex() *globalNameIndex {
	return &globalNameIndex{
		dirIdx: make(map[path.Path]uint32),
	}
}

// dirIndex returns the (existing or freshly assigned) compact index
// for dir. Stable for the life of the ScanDeps. ONLY callers that
// will populate entries for this dir should use this; readers should
// use lookupDir to avoid eagerly assigning indices for dirs that
// were never addDir'd (which inflates the dir count and risks
// hitting the bitset cap).
func (gi *globalNameIndex) dirIndex(dir path.Path) uint32 {
	gi.dirMu.RLock()
	idx, ok := gi.dirIdx[dir]
	gi.dirMu.RUnlock()
	if ok {
		return idx
	}
	gi.dirMu.Lock()
	defer gi.dirMu.Unlock()
	if idx, ok := gi.dirIdx[dir]; ok {
		return idx
	}
	idx = uint32(len(gi.dirs))
	gi.dirIdx[dir] = idx
	gi.dirs = append(gi.dirs, dir)
	return idx
}

// lookupDir returns the compact index for dir if one has been
// assigned, otherwise (0, false). Read-only: never modifies the
// dirIdx map, suitable for fsview.get on the hot path.
func (gi *globalNameIndex) lookupDir(dir path.Path) (uint32, bool) {
	gi.dirMu.RLock()
	idx, ok := gi.dirIdx[dir]
	gi.dirMu.RUnlock()
	return idx, ok
}

// addEntry records that dir (by index) contains a top-level entry
// named name. Idempotent.
func (gi *globalNameIndex) addEntry(dirIdx uint32, name string) {
	v, ok := gi.byName.Load(name)
	if !ok {
		v, _ = gi.byName.LoadOrStore(name, new(dynBitset))
	}
	v.(*dynBitset).Set(dirIdx)
}

// has returns true if dir (by index) contains a top-level entry
// named name.
func (gi *globalNameIndex) has(dirIdx uint32, name string) bool {
	v, ok := gi.byName.Load(name)
	if !ok {
		return false
	}
	return v.(*dynBitset).Has(dirIdx)
}

// lookupName returns the bitset of dir indices containing a top-level
// entry named name, or nil if no dir has registered such an entry.
// Hoisted out of has so a caller probing the same name across many
// dirs (scanner.find iterating ds) can amortise the sync.Map.Load to
// one per find rather than one per probe.
func (gi *globalNameIndex) lookupName(name string) *dynBitset {
	v, ok := gi.byName.Load(name)
	if !ok {
		return nil
	}
	return v.(*dynBitset)
}

// dynBitset is a dynamically-grown bitset of dir indices that
// contain a particular top-level name. The fixed 4096-bit version
// silently dropped bits when chrome's unique-dir count exceeded the
// cap (caused missing source files in remote actions). Words are
// atomic, the slice itself is replaced via atomic.Pointer on growth
// so reads remain lock-free (load pointer + atomic word load + AND
// = ~3 ops, ~10ns).
//
// Memory: typical chrome name is in 1-3 dirs, so most bitsets fit
// in 1-2 words (8-16 bytes). A few common headers (string, vector)
// live in many dirs and grow proportionally.
type dynBitset struct {
	bits atomic.Pointer[[]uint64]
	mu   sync.Mutex // serializes growth + bit-set
}

func (b *dynBitset) Set(idx uint32) {
	// Lock-free fast path: bit already set, nothing to do. Each
	// fresh fsview re-runs addEntry for every top-level name in
	// every dir it scans, so the vast majority of Set calls are
	// duplicates of bits already established by an earlier action.
	// Skipping the mutex on those drops addEntry from ~49s to a
	// handful of seconds on chrome cache-warm.
	if b.Has(idx) {
		return
	}
	b.mu.Lock()
	cur := b.bits.Load()
	wantWords := int(idx>>6) + 1
	if cur == nil || len(*cur) < wantWords {
		grown := make([]uint64, wantWords)
		if cur != nil {
			copy(grown, *cur)
		}
		grown[idx>>6] |= 1 << (idx & 63)
		b.bits.Store(&grown)
	} else {
		// In-place atomic OR. Safe under concurrent reads because
		// readers do an atomic load on the same word.
		atomic.OrUint64(&(*cur)[idx>>6], 1<<(idx&63))
	}
	b.mu.Unlock()
}

func (b *dynBitset) Has(idx uint32) bool {
	cur := b.bits.Load()
	if cur == nil {
		return false
	}
	w := int(idx >> 6)
	if w >= len(*cur) {
		return false
	}
	return atomic.LoadUint64(&(*cur)[w])&(1<<(idx&63)) != 0
}
