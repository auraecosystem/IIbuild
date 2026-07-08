// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"fmt"
	"testing"
	"time"

	"go.chromium.org/build/siso/path"
)

func TestHashFS_UpdateTargetMask_LRU_Eviction(t *testing.T) {
	ctx := t.Context()

	// Create a new HashFS instance. We don't need a real working directory for this test.
	opt := Option{}
	hfs, err := New(ctx, opt)
	if err != nil {
		t.Fatalf("Failed to create HashFS: %v", err)
	}

	// Helper to directly peek at internal state for testing
	getBitID := func(label string) (uint32, bool) {
		hfs.ledgerMu.RLock()
		defer hfs.ledgerMu.RUnlock()
		for id, meta := range hfs.labelDictionary {
			if meta.Label == label {
				return id, true
			}
		}
		return 0, false
	}

	getFileMask := func(fname string) uint64 {
		hfs.ledgerMu.RLock()
		defer hfs.ledgerMu.RUnlock()
		return hfs.fileLabels[fname]
	}

	// 1. Fill the dictionary to its maximum capacity (64 items)
	for i := 1; i <= 64; i++ {
		label := fmt.Sprintf("target-%d", i)
		hfs.UpdateTargetMask(ctx, "", label, []path.Path{"shared_file.txt", path.Path(fmt.Sprintf("file-%d.txt", i))})
		// Add a tiny sleep to ensure LastBuildTimestamp strictly orders the targets for LRU.
		time.Sleep(1 * time.Millisecond)
	}

	// Verify capacity
	hfs.ledgerMu.RLock()
	if len(hfs.labelDictionary) != 64 {
		t.Fatalf("Expected exactly 64 items in label dictionary, got %d", len(hfs.labelDictionary))
	}
	hfs.ledgerMu.RUnlock()

	// Verify "target-1" is in the dictionary (it should be the oldest)
	oldestID, ok := getBitID("target-1")
	if !ok {
		t.Fatalf("Expected target-1 to exist before eviction")
	}

	// Check that shared_file.txt has bits from all 64 targets
	mask := getFileMask("shared_file.txt")
	// Just verify the oldestID bit is set.
	if mask&(1<<oldestID) == 0 {
		t.Fatalf("Expected shared_file.txt to have oldestID bit set")
	}

	// 2. Add the 65th target, which should trigger eviction of "target-1"
	hfs.UpdateTargetMask(ctx, "", "target-65", []path.Path{"shared_file.txt", "file-65.txt"})

	// Verify "target-1" is evicted
	_, ok = getBitID("target-1")
	if ok {
		t.Errorf("Expected target-1 to be evicted (LRU)")
	}

	// Verify "target-65" got assigned the oldestID
	newID, ok := getBitID("target-65")
	if !ok {
		t.Fatalf("Expected target-65 to exist after eviction")
	}
	if newID != oldestID {
		t.Errorf("Expected target-65 to reuse the oldest ID (%d), got %d", oldestID, newID)
	}

	// 3. Verify fileLabels bit scrubbing
	// The oldest bit should be scrubbed from "file-1.txt", dropping it from fileLabels entirely
	if getFileMask("file-1.txt") != 0 {
		t.Errorf("Expected file-1.txt to be removed from fileLabels since its only bit was evicted")
	}

	// "shared_file.txt" should no longer have the oldest bit from target-1, but wait!
	// target-64 was added to shared_file.txt and reused oldestID!
	// So shared_file.txt WILL have the newID bit set because it was re-added.
	// Let's check file-2.txt. It should still have its original bit.
	id2, _ := getBitID("target-2")
	if getFileMask("file-2.txt") != (1 << id2) {
		t.Errorf("Expected file-2.txt to retain its bitmask")
	}
}
