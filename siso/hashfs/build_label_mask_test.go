// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"fmt"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"go.chromium.org/build/siso/path"
)

func TestHashFS_UpdateBuildLabelMask_LRU_Eviction(t *testing.T) {
	ctx := t.Context()

	// Create a new HashFS instance. We don't need a real working directory for this test.
	opt := Option{
		BuildLabel:    "test-target",
		StateFile:     filepath.Join(t.TempDir(), "test_hashfs.state"),
		CompressLevel: 0,
	}
	hfs, err := New(ctx, opt)
	if err != nil {
		t.Fatalf("Failed to create HashFS: %v", err)
	}
	defer hfs.Close(ctx)

	// Helper to directly peek at internal state for testing
	getBitID := func(label string) (uint32, bool) {
		hfs.ledgerMu.RLock()
		defer hfs.ledgerMu.RUnlock()
		for id, meta := range hfs.buildLabelDictionary {
			if meta.BuildLabel == label {
				return id, true
			}
		}
		return 0, false
	}

	getFileMask := func(fname string) uint64 {
		hfs.ledgerMu.RLock()
		defer hfs.ledgerMu.RUnlock()
		return hfs.fileBuildLabels[fname]
	}

	// 1. Fill the dictionary to its maximum capacity (64 items)
	for i := 1; i <= 64; i++ {
		targetName := fmt.Sprintf("target-%d", i)
		hfs.UpdateBuildLabelMask(ctx, "", targetName, []path.Path{"shared_file.txt", path.Path(fmt.Sprintf("file-%d.txt", i))})
		// Add a tiny sleep to ensure LastBuildTimestamp strictly orders the targets for LRU.
		time.Sleep(1 * time.Millisecond)
	}

	// Verify capacity
	hfs.ledgerMu.RLock()
	if len(hfs.buildLabelDictionary) != 64 {
		t.Fatalf("Expected exactly 64 items in target dictionary, got %d", len(hfs.buildLabelDictionary))
	}
	hfs.ledgerMu.RUnlock()

	// Verify "target-1" is in the dictionary (it should be the oldest)
	oldestID, ok := getBitID("target-1")
	if !ok {
		t.Fatalf("Expected target-1 to exist before eviction")
	}

	// Check that shared_file.txt has bits from all 64 labels
	mask := getFileMask("shared_file.txt")
	if mask != ^uint64(0) {
		t.Fatalf("Expected shared_file.txt to have all 64 bits set, got %x", mask)
	}

	// 2. Add the 65th label, which should trigger eviction of "target-1"
	hfs.UpdateBuildLabelMask(ctx, "", "target-65", []path.Path{"shared_file.txt", "file-65.txt"})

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

func TestHashFS_UpdateBuildLabelMask_Basic(t *testing.T) {
	ctx := t.Context()
	hfs, err := New(ctx, Option{})
	if err != nil {
		t.Fatalf("Failed to create HashFS: %v", err)
	}
	defer hfs.Close(ctx)

	execRoot := "/root"
	if runtime.GOOS == "windows" {
		execRoot = "C:/root"
	}

	// 1. Try empty target and empty files
	hfs.UpdateBuildLabelMask(ctx, execRoot, "", []path.Path{"file.txt"}) // Empty target
	hfs.UpdateBuildLabelMask(ctx, execRoot, "target-x", []path.Path{})   // Empty files
	hfs.ledgerMu.RLock()
	if len(hfs.buildLabelDictionary) != 0 || len(hfs.fileBuildLabels) != 0 {
		t.Errorf("Expected empty maps for empty target or files, got targets: %v, files: %v", hfs.buildLabelDictionary, hfs.fileBuildLabels)
	}
	hfs.ledgerMu.RUnlock()

	// 2. Test basic insertion and path normalization
	hfs.UpdateBuildLabelMask(ctx, execRoot, "target-a", []path.Path{"file1.txt"})

	var idA uint32
	hfs.ledgerMu.RLock()
	for id, meta := range hfs.buildLabelDictionary {
		if meta.BuildLabel == "target-a" {
			idA = id
		}
	}
	hfs.ledgerMu.RUnlock()
	if idA == 0 && len(hfs.buildLabelDictionary) == 0 {
		t.Fatalf("target-a was not registered in dictionary")
	}

	// Check path key normalization
	expectedKey := "root/file1.txt"
	if runtime.GOOS == "windows" {
		expectedKey = "C:/root/file1.txt"
	}

	hfs.ledgerMu.RLock()
	mask, exists := hfs.fileBuildLabels[expectedKey]
	hfs.ledgerMu.RUnlock()
	if !exists {
		t.Errorf("Expected key %q to exist in fileLabels", expectedKey)
	}
	if mask != (1 << idA) {
		t.Errorf("Expected mask to be %b, got %b", 1<<idA, mask)
	}

	// 3. Test target reuse (updates timestamp, reuses same ID)
	hfs.UpdateBuildLabelMask(ctx, execRoot, "target-a", []path.Path{"file2.txt"})
	hfs.ledgerMu.RLock()
	dictionaryLen := len(hfs.buildLabelDictionary)
	hfs.ledgerMu.RUnlock()
	if dictionaryLen != 1 {
		t.Errorf("Expected only 1 target in dictionary, got %d", dictionaryLen)
	}

	// 4. Test bitwise OR overlap on shared files
	hfs.UpdateBuildLabelMask(ctx, execRoot, "target-b", []path.Path{"file2.txt"})

	var idB uint32
	hfs.ledgerMu.RLock()
	for id, meta := range hfs.buildLabelDictionary {
		if meta.BuildLabel == "target-b" {
			idB = id
		}
	}
	hfs.ledgerMu.RUnlock()

	expectedOverlapKey := "root/file2.txt"
	if runtime.GOOS == "windows" {
		expectedOverlapKey = "C:/root/file2.txt"
	}

	hfs.ledgerMu.RLock()
	overlapMask := hfs.fileBuildLabels[expectedOverlapKey]
	hfs.ledgerMu.RUnlock()

	expectedMask := (uint64(1) << idA) | (uint64(1) << idB)
	if overlapMask != expectedMask {
		t.Errorf("Expected overlap mask to be %b, got %b", expectedMask, overlapMask)
	}
}

func TestHashFS_UpdateBuildLabelMask_LRU_Ordering(t *testing.T) {
	ctx := t.Context()
	hfs, err := New(ctx, Option{})
	if err != nil {
		t.Fatalf("Failed to create HashFS: %v", err)
	}
	defer hfs.Close(ctx)

	checkTargetExists := func(target string) bool {
		hfs.ledgerMu.RLock()
		defer hfs.ledgerMu.RUnlock()
		for _, meta := range hfs.buildLabelDictionary {
			if meta.BuildLabel == target {
				return true
			}
		}
		return false
	}

	// 1. Fill the dictionary to capacity (64 targets)
	for i := 1; i <= 64; i++ {
		targetName := fmt.Sprintf("target-%d", i)
		hfs.UpdateBuildLabelMask(ctx, "", targetName, []path.Path{"shared.txt"})
		time.Sleep(1 * time.Millisecond) // strictly order timestamps
	}

	// target-1 is now the oldest.
	// 2. Re-access target-1 to update its timestamp, making it the newest
	hfs.UpdateBuildLabelMask(ctx, "", "target-1", []path.Path{"shared.txt"})
	time.Sleep(1 * time.Millisecond)

	// target-2 should now be the oldest
	// 3. Add target-65, which should evict target-2 (since target-1 was touched)
	hfs.UpdateBuildLabelMask(ctx, "", "target-65", []path.Path{"shared.txt"})

	// target-1 should still exist!
	if !checkTargetExists("target-1") {
		t.Errorf("Expected target-1 to NOT be evicted because its timestamp was updated")
	}

	// target-2 should be evicted!
	if checkTargetExists("target-2") {
		t.Errorf("Expected target-2 to be evicted (LRU)")
	}
}
