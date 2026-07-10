// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"context"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	pb "go.chromium.org/build/siso/hashfs/proto"
	"go.chromium.org/build/siso/path"
)

// UpdateTargetMask applies the bitmask for the given target to the provided files.
// It manages target bit allocations dynamically up to 64 targets, utilizing an LRU
// eviction strategy if the mask space overflows.
func (hfs *HashFS) UpdateTargetMask(ctx context.Context, execRoot, target string, files []path.Path) {
	if target == "" || len(files) == 0 {
		return
	}

	hfs.ledgerMu.Lock()
	defer hfs.ledgerMu.Unlock()

	bitID := hfs.allocateBitIDLocked(target)
	mask := uint64(1) << bitID

	for _, f := range files {
		absPath := string(f)
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(execRoot, absPath)
		}
		absPath = filepath.ToSlash(absPath)
		absPath = normalizeLedgerKey(absPath)
		// Siso paths in .siso_fs_state are stored without leading slash in activeFiles map during Save().
		hfs.fileTargets[absPath] |= mask
	}
}

// allocateBitIDLocked assigns a unique 0..63 bit ID for the target.
// It must be called with ledgerMu held.
func (hfs *HashFS) allocateBitIDLocked(target string) uint32 {
	var oldestID uint32
	var oldestTime int64 = math.MaxInt64

	// Check if target already exists and find the oldest target for potential eviction.
	for id, metadata := range hfs.targetDictionary {
		if metadata.Target == target {
			metadata.LastBuildTimestamp = time.Now().UnixNano()
			return id
		}
		if metadata.LastBuildTimestamp < oldestTime {
			oldestTime = metadata.LastBuildTimestamp
			oldestID = id
		}
	}

	// Try to allocate a new bit ID if there is room.
	if len(hfs.targetDictionary) < 64 {
		var newID uint32 = 0
		for ; newID <= 63; newID++ {
			if _, ok := hfs.targetDictionary[newID]; !ok {
				hfs.targetDictionary[newID] = &pb.TargetMetadata{
					Target:             target,
					LastBuildTimestamp: time.Now().UnixNano(),
				}
				return newID
			}
		}
	}

	// We are at capacity (64 items). Evict the oldest.
	evictMask := uint64(1) << oldestID
	clearMask := ^evictMask

	// Scrub the evicted bit from all files.
	for f, m := range hfs.fileTargets {
		newMask := m & clearMask
		if newMask == 0 {
			delete(hfs.fileTargets, f)
		} else {
			hfs.fileTargets[f] = newMask
		}
	}

	// Re-purpose the oldest ID for the new target.
	hfs.targetDictionary[oldestID] = &pb.TargetMetadata{
		Target:             target,
		LastBuildTimestamp: time.Now().UnixNano(),
	}

	return oldestID
}

// normalizeLedgerKey normalizes a path string to match Siso's internal ledger key format.
// Siso drops the leading slash for absolute paths on non-Windows platforms.
func normalizeLedgerKey(p string) string {
	if runtime.GOOS != "windows" {
		return strings.TrimPrefix(p, "/")
	}
	return p
}
