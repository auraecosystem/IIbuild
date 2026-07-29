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

// TestFUSERegisterFilesImmediate checks the two pull urgencies: IMMEDIATE
// prefetches the blob into the store right away, ON_ACCESS waits for the
// first read through the mount.
func TestFUSERegisterFilesImmediate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// Seed the fake CAS with the two blobs.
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

	// Prefetch is asynchronous, so poll for the blob.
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

	gotContent1, err := os.ReadFile(immediateCachePath)
	if err != nil {
		t.Fatalf("Failed to read prefetched file from cache: %v", err)
	}
	if !bytes.Equal(gotContent1, content1) {
		t.Errorf("Prefetched file content mismatch: got %q, want %q", gotContent1, content1)
	}

	// The ON_ACCESS blob must still be absent.
	onAccessCachePath := filepath.Join(casRoot, rdg2.Hash[:2], rdg2.Hash[2:])
	if _, err := os.Stat(onAccessCachePath); err == nil {
		t.Errorf("ON_ACCESS file was pre-fetched but it shouldn't be")
	}

	// Reading it through the mount triggers the fetch.
	mountOnAccessPath := filepath.Join(mountDir, "on_access.txt")
	gotContent2, err := os.ReadFile(mountOnAccessPath)
	if err != nil {
		t.Fatalf("Failed to read ON_ACCESS file via FUSE: %v", err)
	}
	if !bytes.Equal(gotContent2, content2) {
		t.Errorf("ON_ACCESS file content mismatch: got %q, want %q", gotContent2, content2)
	}

	if _, err := os.Stat(onAccessCachePath); err != nil {
		t.Errorf("ON_ACCESS file was not fetched after access: %v", err)
	}
}

// TestFUSERegisterFilesLocalOutputPreserved registers a file a local step just
// wrote. Its bytes must move from the upper layer into the CAS store and stay
// readable through the mount, without any remote fetch.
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

	// A local compiler wrote this output into the upper layer.
	filePath := "out_local.txt"
	upperPath := filepath.Join(upperDir, filePath)
	content := []byte("local compiler output content")
	if err := os.WriteFile(upperPath, content, 0644); err != nil {
		t.Fatalf("Failed to write local file to upper: %v", err)
	}

	h := sha256.Sum256(content)
	hashStr := hex.EncodeToString(h[:])
	size := int64(len(content))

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

	// The upper copy is gone and the blob is in the store.
	if _, err := os.Stat(upperPath); !os.IsNotExist(err) {
		t.Errorf("Local file was NOT deleted from upperDir: %v", err)
	}

	casPath := filepath.Join(casRoot, hashStr[:2], hashStr[2:])
	if _, err := os.Stat(casPath); err != nil {
		t.Errorf("Local file was NOT moved to CAS cache: %v", err)
	}

	gotContent, err := os.ReadFile(casPath)
	if err != nil {
		t.Fatalf("Failed to read file from CAS cache: %v", err)
	}
	if !bytes.Equal(gotContent, content) {
		t.Errorf("CAS cache file content mismatch: got %q, want %q", gotContent, content)
	}

	// The mount serves it from the store, with no remote call.
	mountPath := filepath.Join(mountDir, filePath)
	gotMountContent, err := os.ReadFile(mountPath)
	if err != nil {
		t.Fatalf("Failed to read file via FUSE mount: %v", err)
	}
	if !bytes.Equal(gotMountContent, content) {
		t.Errorf("FUSE mount file content mismatch: got %q, want %q", gotMountContent, content)
	}
}

// TestFUSERegisterFilesSizeMismatchDeleted registers a path whose upper file
// has the wrong size, as a cancelled local racer leaves behind. The stale file
// must be dropped and the mount must serve the registered remote content.
func TestFUSERegisterFilesSizeMismatchDeleted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	cServer := server.New(m.VFS, m.Store, mountDir)

	validContent := bytes.Repeat([]byte("a"), 100)
	validDigest, err := fakeRE.Put(ctx, validContent)
	if err != nil {
		t.Fatalf("Failed to put valid file to fake CAS: %v", err)
	}
	validHash := validDigest.Hash
	validSize := validDigest.SizeBytes

	// A cancelled local racer left a truncated file in the upper layer.
	filePath := "corrupted_racer.txt"
	upperPath := filepath.Join(upperDir, filePath)
	corruptedContent := []byte("truncated") // size 9, mismatch with 100
	if err := os.WriteFile(upperPath, corruptedContent, 0644); err != nil {
		t.Fatalf("Failed to write local file to upper: %v", err)
	}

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

	// The size mismatch must remove the upper file.
	if _, err := os.Stat(upperPath); !os.IsNotExist(err) {
		t.Errorf("Corrupted file was NOT deleted from upperDir: %v", err)
	}

	// The mount then fetches the registered content instead.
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
