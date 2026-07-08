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

// UpdateTargetMask applies the bitmask for the given target label to the provided files.
// It manages target bit allocations dynamically up to 63 targets, utilizing an LRU
// eviction strategy if the mask space overflows.
func (hfs *HashFS) UpdateTargetMask(ctx context.Context, execRoot, label string, files []path.Path) {
	if label == "" || len(files) == 0 {
		return
	}

	hfs.ledgerMu.Lock()
	defer hfs.ledgerMu.Unlock()

	if hfs.labelDictionary == nil {
		hfs.labelDictionary = make(map[uint32]*pb.TargetMetadata)
	}
	if hfs.fileLabels == nil {
		hfs.fileLabels = make(map[string]uint64)
	}

	bitID := hfs.allocateBitIDLocked(label)
	mask := uint64(1) << bitID

	for _, f := range files {
		absPath := string(f)
		if !filepath.IsAbs(absPath) {
			absPath = filepath.ToSlash(filepath.Join(execRoot, absPath))
		}
		absPath = normalizeLedgerKey(absPath)
		// Siso paths in .siso_fs_state are stored without leading slash in activeFiles map during Save().
		hfs.fileLabels[absPath] |= mask
	}
}

// allocateBitIDLocked assigns a unique 1..63 bit ID for the label.
// It must be called with ledgerMu held.
func (hfs *HashFS) allocateBitIDLocked(label string) uint32 {
	var oldestID uint32
	var oldestTime int64 = math.MaxInt64

	// Check if label already exists and find the oldest label for potential eviction.
	for id, metadata := range hfs.labelDictionary {
		if metadata.Label == label {
			metadata.LastBuildTimestamp = time.Now().UnixNano()
			return id
		}
		if metadata.LastBuildTimestamp < oldestTime {
			oldestTime = metadata.LastBuildTimestamp
			oldestID = id
		}
	}

	// Try to allocate a new bit ID if there is room.
	// We use 1..63 because bit 0 (value 1) is reserved for 'untracked' or default state if needed.
	if len(hfs.labelDictionary) < 63 {
		var newID uint32 = 1
		for ; newID <= 63; newID++ {
			if _, ok := hfs.labelDictionary[newID]; !ok {
				hfs.labelDictionary[newID] = &pb.TargetMetadata{
					Label:              label,
					LastBuildTimestamp: time.Now().UnixNano(),
				}
				return newID
			}
		}
	}

	// We are at capacity (63 items). Evict the oldest.
	evictMask := uint64(1) << oldestID
	clearMask := ^evictMask

	// Scrub the evicted bit from all files.
	for f, m := range hfs.fileLabels {
		newMask := m & clearMask
		if newMask == 0 {
			delete(hfs.fileLabels, f)
		} else {
			hfs.fileLabels[f] = newMask
		}
	}

	// Re-purpose the oldest ID for the new label.
	hfs.labelDictionary[oldestID] = &pb.TargetMetadata{
		Label:              label,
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
