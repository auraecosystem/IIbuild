// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"go.chromium.org/build/siso/path"
)

// nameIndex inverts (dir, top) → exists into top → list-of-dirs.
// fsview.get answers "does dir contain top?" via a single Go-map
// lookup on top followed by a short linear scan; the previous
// (dir, top) implementation iterated the search-dir loop and paid a
// sync.Map.Load per probe (~950ns), which dominated scandeps CPU.
//
// Why this is faster than a (dir, top) bloom (iter 43-44 results).
// A bloom hashes BOTH dir and top per probe; FNV-1a over ~50-100 char
// inputs is ~130ns and runs on 1.18B probes. The saved sync.Map.Load
// (~40ns net per skipped probe) doesn't cover the hash cost. The
// inverted index hashes ONLY top (~10-30ns Go map probe), then
// returns immediately for the vast majority of negatives (top is
// not in the table at all, or it is and the dir isn't in its short
// dir-list). No double work.
//
// Memory. Per fsview ~5000 unique top entries × ~3 dirs avg × ~30
// bytes/entry = ~450 KB. With ~16 active scanners, ~7 MB. Bounded.
//
// Lifecycle. Per-fsview, populated lazily in addDir (gated on
// topEnts presence so repeated pushDir calls don't re-walk
// dents.Range), reset between scanner reuses.
type nameIndex struct {
	// top → list of dirs (within this fsview) that contain a
	// top-level entry named top. Linear scan inside the slice;
	// chrome's typical fan-out is 1-3 dirs per name.
	byName map[string][]path.Path
}

func (ni *nameIndex) reset() {
	clear(ni.byName)
}

// add records that dir contains a top-level entry named top.
func (ni *nameIndex) add(dir path.Path, top string) {
	ni.byName[top] = append(ni.byName[top], dir)
}

// has returns true if dir contains a top-level entry named top.
func (ni *nameIndex) has(dir path.Path, top string) bool {
	dirs := ni.byName[top]
	for _, d := range dirs {
		if d == dir {
			return true
		}
	}
	return false
}
