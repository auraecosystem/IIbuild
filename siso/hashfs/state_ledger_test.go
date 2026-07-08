// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/testing/protocmp"

	pb "go.chromium.org/build/siso/hashfs/proto"
	"go.chromium.org/build/siso/path"
)

func TestTargetLedger_PersistenceAndValidation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// 1. Create physical files so they are valid active entries when HashFS loads.
	// HashFS SetState uses Lstat on the local disk.
	active1 := filepath.Join(dir, "active1.txt")
	active2 := filepath.Join(dir, "active2.txt")
	active3 := filepath.Join(dir, "active3.txt")
	if err := os.WriteFile(active1, []byte("data1"), 0644); err != nil {
		t.Fatalf("failed to create active1.txt: %v", err)
	}
	if err := os.WriteFile(active2, []byte("data2"), 0644); err != nil {
		t.Fatalf("failed to create active2.txt: %v", err)
	}
	if err := os.WriteFile(active3, []byte("data3"), 0644); err != nil {
		t.Fatalf("failed to create active3.txt: %v", err)
	}

	fi1, _ := os.Stat(active1)
	fi2, _ := os.Stat(active2)
	fi3, _ := os.Stat(active3)

	// We create a pb.State containing the entries, plus our target tracking maps.
	state := &pb.State{
		Entries: []*pb.Entry{
			{
				Id:      &pb.FileID{ModTime: fi1.ModTime().UnixNano()},
				Name:    "active1.txt",
				Digest:  &pb.Digest{Hash: "d1", SizeBytes: 5},
				CmdHash: []byte("fakehash1"), // Marked as previously generated
			},
			{
				Id:      &pb.FileID{ModTime: fi2.ModTime().UnixNano()},
				Name:    "active2.txt",
				Digest:  &pb.Digest{Hash: "d2", SizeBytes: 5},
				CmdHash: []byte("fakehash2"),
			},
			{
				Id:      &pb.FileID{ModTime: fi3.ModTime().UnixNano()},
				Name:    "active3.txt",
				Digest:  &pb.Digest{Hash: "d3", SizeBytes: 5},
				CmdHash: []byte("fakehash3"),
			},
		},
		LabelDictionary: map[uint32]*pb.TargetMetadata{
			1: {Label: "base:base", LastBuildTimestamp: time.Now().UnixNano()},
		},
		FileLabels: map[string]uint64{
			"active1.txt": 1,
			"active2.txt": 1,
			"ghost.txt":   1, // ghost.txt is explicitly NOT in Entries or on disk
		},
	}

	// Initialize HashFS with our TempDir as the root implicitly by changing dir
	// (HashFS resolves paths relative to cwd).
	origWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	defer os.Chdir(origWd)

	opt := Option{
		SetStateLogger: os.Stdout,
	}
	hfs, err := New(ctx, opt)
	if err != nil {
		t.Fatalf("hashfs.New: %v", err)
	}

	// 2. SetState: Load Validation occurs here.
	// The ghost.txt entry should be automatically dropped from hfs.fileLabels.
	err = hfs.SetState(ctx, state)
	if err != nil {
		t.Fatalf("SetState failed: %v", err)
	}
	if err := hfs.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady failed: %v", err)
	}

	hfs.ledgerMu.Lock()
	hfs.fileLabels["active1.txt"] = 1
	hfs.fileLabels["active2.txt"] = 2
	hfs.fileLabels["active3.txt"] = 3
	hfs.ledgerMu.Unlock()

	// 3. Runtime Hook Validation: Remove a file, ensure it's deleted from target tracking maps
	err = hfs.Remove(ctx, "", "active2.txt")
	if err != nil {
		t.Fatalf("Remove active2.txt failed: %v", err)
	}

	hfs.ForgetOutputs(ctx, "", []path.Path{"active3.txt"})

	// Check that runtime hooks fired
	hfs.ledgerMu.RLock()
	_, ok1 := hfs.fileLabels["active1.txt"]
	_, ok2 := hfs.fileLabels["active2.txt"]
	_, ok3 := hfs.fileLabels["active3.txt"]
	hfs.ledgerMu.RUnlock()

	if !ok1 {
		t.Errorf("active1.txt should NOT have been deleted")
	}
	if ok2 {
		t.Errorf("active2.txt was not deleted from FileLabels by Remove()")
	}
	if ok3 {
		t.Errorf("active3.txt was not deleted from FileLabels by ForgetOutputs()")
	}

	// 4. Save Validation: State() export
	outState := hfs.State(ctx)

	// LabelDictionary should be persisted exactly.
	if diff := cmp.Diff(state.LabelDictionary, outState.LabelDictionary, protocmp.Transform()); diff != "" {
		t.Errorf("LabelDictionary mismatch (-want +got):\n%s", diff)
	}

	// FileLabels should contain ONLY "active1.txt".
	// "ghost.txt" was purged by Load Validation.
	// "active2.txt" was purged by Runtime Deletion hook.
	wantFileLabels := map[string]uint64{
		"active1.txt": 1,
	}

	if diff := cmp.Diff(wantFileLabels, outState.FileLabels); diff != "" {
		t.Errorf("FileLabels mismatch (-want +got):\n%s", diff)
	}
}
