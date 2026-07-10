// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/path"
)

func TestHashFS_GarbageCollectTarget(t *testing.T) {
	ctx := t.Context()

	// Set up a temporary directory to act as our workspace for physical deletion tests
	tempDir := filepath.Join(t.TempDir(), "out")
	os.MkdirAll(tempDir, 0755)

	opt := Option{}
	hfs, err := New(ctx, opt)
	if err != nil {
		t.Fatalf("hashfs.New: %v", err)
	}

	// Create two dummy files
	fileA := filepath.Join(tempDir, "fileA.txt")
	fileB := filepath.Join(tempDir, "fileB.txt")
	os.WriteFile(fileA, []byte("A"), 0644)
	os.WriteFile(fileB, []byte("B"), 0644)

	// Update Target Masks
	// target-1 generates both fileA and fileB
	hfs.UpdateTargetMask(ctx, "", "target-1", []path.Path{path.Path(fileA), path.Path(fileB)})

	// target-2 also uses fileB (shared file)
	hfs.UpdateTargetMask(ctx, "", "target-2", []path.Path{path.Path(fileB)})

	// Wait for HashFS background initialization to complete
	hfs.WaitReady(ctx)

	// Run GC for target-1
	count, _, err := hfs.GarbageCollectTarget(ctx, []string{"target-1"}, 0, false)
	if err != nil {
		t.Fatalf("GarbageCollectTarget failed: %v", err)
	}

	if count != 1 {
		t.Errorf("Expected 1 file deleted, got %d", count)
	}

	if _, err := os.Stat(fileA); !os.IsNotExist(err) {
		t.Errorf("Expected %q to be deleted, but it still exists", fileA)
	}

	if _, err := os.Stat(fileB); err != nil {
		t.Errorf("Expected %q to be preserved, but it was deleted", fileB)
	}
}

func TestHashFS_GarbageCollectTarget_RetainLastX(t *testing.T) {
	ctx := t.Context()
	tempDir := filepath.Join(t.TempDir(), "out")
	os.MkdirAll(tempDir, 0755)

	opt := Option{}
	hfs, err := New(ctx, opt)
	if err != nil {
		t.Fatalf("hashfs.New: %v", err)
	}

	fileOld := filepath.Join(tempDir, "old.txt")
	fileNew := filepath.Join(tempDir, "new.txt")
	os.WriteFile(fileOld, []byte("O"), 0644)
	os.WriteFile(fileNew, []byte("N"), 0644)

	// Update Target Masks
	hfs.UpdateTargetMask(ctx, "", "target-old", []path.Path{path.Path(fileOld)})

	// Simulate time passing (in real app, Timestamp is updated on start)
	hfs.ledgerMu.Lock()
	for id, meta := range hfs.labelDictionary {
		if meta.Label == "target-old" {
			meta.LastBuildTimestamp -= 1000 // Make it old
			hfs.labelDictionary[id] = meta
			break
		}
	}
	hfs.ledgerMu.Unlock()

	hfs.UpdateTargetMask(ctx, "", "target-new", []path.Path{path.Path(fileNew)})

	hfs.WaitReady(ctx)

	// Keep last 1 target (should keep target-new, evict target-old)
	count, _, err := hfs.GarbageCollectTarget(ctx, nil, 1, false)
	if err != nil {
		t.Fatalf("GarbageCollectTarget failed: %v", err)
	}

	if count != 1 {
		t.Errorf("Expected 1 file deleted, got %d", count)
	}

	if _, err := os.Stat(fileOld); !os.IsNotExist(err) {
		t.Errorf("Expected %q to be deleted, but it still exists", fileOld)
	}

	if _, err := os.Stat(fileNew); err != nil {
		t.Errorf("Expected %q to be preserved, but it was deleted", fileNew)
	}
}
