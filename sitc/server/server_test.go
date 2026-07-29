// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package server_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/siso/reapi/reapitest"
	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"

	"go.chromium.org/build/sitc/server"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

func TestFUSERegisterFilesImmediate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// Pre-populate fake CAS with some files
	content1 := []byte("immediate content")
	rdg1, err := fakeRE.Put(ctx, content1)
	if err != nil {
		t.Fatalf("Failed to put to fake CAS: %v", err)
	}

	content2 := []byte("on_access content")
	rdg2, err := fakeRE.Put(ctx, content2)
	if err != nil {
		t.Fatalf("Failed to put to fake CAS: %v", err)
	}

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	mountDir := m.MountDir
	casRoot := m.CASRoot

	cServer := server.New(m.VFS, m.Store, mountDir)
	cServer.StartPrefetchWorkers(10)

	// 4. Register files
	req := &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path:    "immediate.txt",
				Hash:    rdg1.Hash,
				Size:    uint64(rdg1.SizeBytes),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_IMMEDIATE,
			},
			{
				Path:    "on_access.txt",
				Hash:    rdg2.Hash,
				Size:    uint64(rdg2.SizeBytes),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
		},
	}

	resp, err := cServer.RegisterFiles(ctx, req)
	if err != nil {
		t.Fatalf("RegisterFiles failed: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	// Wait for asynchronous prefetch to complete (since it is async)
	immediateCachePath := filepath.Join(casRoot, rdg1.Hash[:2], rdg1.Hash[2:])
	var gotStat bool
	for range 20 { // 2 seconds total timeout (20 * 100ms)
		if _, err := os.Stat(immediateCachePath); err == nil {
			gotStat = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !gotStat {
		t.Fatalf("Immediate file was not prefetched to cache (timeout)")
	}

	// Verify the content of the prefetched file in cache
	gotContent1, err := os.ReadFile(immediateCachePath)
	if err != nil {
		t.Fatalf("Failed to read prefetched file from cache: %v", err)
	}
	if !bytes.Equal(gotContent1, content1) {
		t.Errorf("Prefetched file content mismatch: got %q, want %q", gotContent1, content1)
	}

	// Verify ON_ACCESS file is NOT prefetched
	onAccessCachePath := filepath.Join(casRoot, rdg2.Hash[:2], rdg2.Hash[2:])
	if _, err := os.Stat(onAccessCachePath); err == nil {
		t.Errorf("ON_ACCESS file was pre-fetched but it shouldn't be")
	}

	// Now read ON_ACCESS file via FUSE mount to trigger fetch
	mountOnAccessPath := filepath.Join(mountDir, "on_access.txt")
	gotContent2, err := os.ReadFile(mountOnAccessPath)
	if err != nil {
		t.Fatalf("Failed to read ON_ACCESS file via FUSE: %v", err)
	}
	if !bytes.Equal(gotContent2, content2) {
		t.Errorf("ON_ACCESS file content mismatch: got %q, want %q", gotContent2, content2)
	}

	// Verify it is now in cache
	if _, err := os.Stat(onAccessCachePath); err != nil {
		t.Errorf("ON_ACCESS file was not fetched after access: %v", err)
	}
}

func TestFUSERegisterFilesLocalOutputPreserved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	upperDir := m.UpperDir
	mountDir := m.MountDir
	casRoot := m.CASRoot

	cServer := server.New(m.VFS, m.Store, mountDir)

	// Create a local output file in upperDir physically (simulating local compiler execution)
	filePath := "out_local.txt"
	upperPath := filepath.Join(upperDir, filePath)
	content := []byte("local compiler output content")
	if err := os.WriteFile(upperPath, content, 0644); err != nil {
		t.Fatalf("Failed to write local file to upper: %v", err)
	}

	// Compute digest of the local file
	h := sha256.Sum256(content)
	hashStr := hex.EncodeToString(h[:])
	size := int64(len(content))

	// 4. Register the file
	req := &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path:    filePath,
				Hash:    hashStr,
				Size:    uint64(size),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
		},
	}

	resp, err := cServer.RegisterFiles(ctx, req)
	if err != nil {
		t.Fatalf("RegisterFiles failed: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	// 5. Verify it was moved out of upperDir
	if _, err := os.Stat(upperPath); !os.IsNotExist(err) {
		t.Errorf("Local file was NOT deleted from upperDir: %v", err)
	}

	// 6. Verify it was moved into casRoot cache
	casPath := filepath.Join(casRoot, hashStr[:2], hashStr[2:])
	if _, err := os.Stat(casPath); err != nil {
		t.Errorf("Local file was NOT moved to CAS cache: %v", err)
	}

	// Verify content in CAS cache
	gotContent, err := os.ReadFile(casPath)
	if err != nil {
		t.Fatalf("Failed to read file from CAS cache: %v", err)
	}
	if !bytes.Equal(gotContent, content) {
		t.Errorf("CAS cache file content mismatch: got %q, want %q", gotContent, content)
	}

	// 7. Verify we can read it via FUSE mount (should hit CAS cache, no RBE calls)
	mountPath := filepath.Join(mountDir, filePath)
	gotMountContent, err := os.ReadFile(mountPath)
	if err != nil {
		t.Fatalf("Failed to read file via FUSE mount: %v", err)
	}
	if !bytes.Equal(gotMountContent, content) {
		t.Errorf("FUSE mount file content mismatch: got %q, want %q", gotMountContent, content)
	}
}

func TestFUSERegisterFilesSizeMismatchDeleted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	cServer := server.New(m.VFS, m.Store, mountDir)

	// Prepare remote content (valid)
	validContent := bytes.Repeat([]byte("a"), 100)
	validDigest, err := fakeRE.Put(ctx, validContent)
	if err != nil {
		t.Fatalf("Failed to put valid file to fake CAS: %v", err)
	}
	validHash := validDigest.Hash
	validSize := validDigest.SizeBytes

	// Create a corrupted local file in upperDir (simulating cancelled local racer)
	filePath := "corrupted_racer.txt"
	upperPath := filepath.Join(upperDir, filePath)
	corruptedContent := []byte("truncated") // size 9, mismatch with 100
	if err := os.WriteFile(upperPath, corruptedContent, 0644); err != nil {
		t.Fatalf("Failed to write local file to upper: %v", err)
	}

	// 4. Register the file with the valid remote size and hash
	req := &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path:    filePath,
				Hash:    validHash,
				Size:    uint64(validSize),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
		},
	}

	resp, err := cServer.RegisterFiles(ctx, req)
	if err != nil {
		t.Fatalf("RegisterFiles failed: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	// 5. Verify it was DELETED from upperDir due to size mismatch
	if _, err := os.Stat(upperPath); !os.IsNotExist(err) {
		t.Errorf("Corrupted file was NOT deleted from upperDir: %v", err)
	}

	// 6. Verify we can read it via FUSE mount (should fetch from fake RE)
	mountPath := filepath.Join(mountDir, filePath)
	gotContent, err := os.ReadFile(mountPath)
	if err != nil {
		t.Fatalf("Failed to read file via FUSE: %v", err)
	}
	if !bytes.Equal(gotContent, validContent) {
		t.Errorf("Content mismatch: got %q, want %q", gotContent, validContent)
	}
}

func TestFUSERegisterFilesStaleSameSizeNotAdopted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})

	cServer := server.New(m.VFS, m.Store, m.MountDir)

	// Remote content and a stale upper file with the SAME size but
	// different bytes (a retained upper dir from a previous session).
	validContent := bytes.Repeat([]byte("a"), 100)
	staleContent := bytes.Repeat([]byte("b"), 100)
	validDigest, err := fakeRE.Put(ctx, validContent)
	if err != nil {
		t.Fatalf("Failed to put valid file to fake CAS: %v", err)
	}

	filePath := "stale_same_size.txt"
	upperPath := filepath.Join(m.UpperDir, filePath)
	if err := os.WriteFile(upperPath, staleContent, 0644); err != nil {
		t.Fatalf("Failed to write stale file to upper: %v", err)
	}

	resp, err := cServer.RegisterFiles(ctx, &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path:    filePath,
				Hash:    validDigest.Hash,
				Size:    uint64(validDigest.SizeBytes),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
		},
	})
	if err != nil {
		t.Fatalf("RegisterFiles failed: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	// The stale bytes must not be in the CAS store under the valid hash.
	casPath := filepath.Join(m.CASRoot, validDigest.Hash[:2], validDigest.Hash[2:])
	if got, err := os.ReadFile(casPath); err == nil && !bytes.Equal(got, validContent) {
		t.Errorf("CAS blob %s holds stale bytes: got %q, want %q or absent", validDigest.Hash, got, validContent)
	}

	// Reading through the mount must serve the valid remote content.
	gotContent, err := os.ReadFile(filepath.Join(m.MountDir, filePath))
	if err != nil {
		t.Fatalf("Failed to read file via FUSE: %v", err)
	}
	if !bytes.Equal(gotContent, validContent) {
		t.Errorf("Content mismatch: got %q, want %q", gotContent, validContent)
	}
}
