// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestOpenTruncRewriteShorter verifies that reopening an existing upper
// file with O_TRUNC actually truncates it: a shorter rewrite must not
// leave stale trailing bytes.
func TestOpenTruncRewriteShorter(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})

	p := filepath.Join(m.MountDir, "f.txt")
	if err := os.WriteFile(p, []byte("long content 1234567890"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	f, err := os.OpenFile(p, os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("OpenFile(O_TRUNC): %v", err)
	}
	if _, err := f.Write([]byte("short")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "short" {
		t.Errorf("content after O_TRUNC rewrite = %q, want %q", got, "short")
	}
	if fi, err := os.Stat(p); err != nil {
		t.Fatalf("Stat: %v", err)
	} else if fi.Size() != 5 {
		t.Errorf("size after O_TRUNC rewrite = %d, want 5", fi.Size())
	}
}

// TestTruncateRemoteFileMaterializes verifies that truncate(2) on a
// CAS-backed file creates a physical upper copy, so the truncation
// survives later opens instead of living only in node memory.
func TestTruncateRemoteFileMaterializes(t *testing.T) {
	m := mountRemoteTree(t, map[string][]byte{"r.txt": []byte("0123456789")}, nil)

	p := filepath.Join(m.MountDir, "r.txt")
	if err := os.Truncate(p, 4); err != nil {
		t.Fatalf("Truncate: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(m.UpperDir, "r.txt")); err != nil {
		t.Errorf("upper copy after truncate: %v", err)
	} else if fi.Size() != 4 {
		t.Errorf("upper copy size = %d, want 4", fi.Size())
	}

	// An append after the truncate must build on the truncated content.
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatalf("OpenFile(O_APPEND): %v", err)
	}
	if _, err := f.Write([]byte("ab")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "0123ab" {
		t.Errorf("content after truncate+append = %q, want %q", got, "0123ab")
	}
}

// TestTruncateLowerFileToZero verifies the truncate-to-zero path for a
// lower-only file: a following append must not bring back the old bytes.
func TestTruncateLowerFileToZero(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})

	if err := os.WriteFile(filepath.Join(m.LowerDir, "l.txt"), []byte("0123456789"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	p := filepath.Join(m.MountDir, "l.txt")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if err := os.Truncate(p, 0); err != nil {
		t.Fatalf("Truncate: %v", err)
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatalf("OpenFile(O_APPEND): %v", err)
	}
	if _, err := f.Write([]byte("x")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "x" {
		t.Errorf("content after truncate+append = %q, want %q", got, "x")
	}
}

// TestOpenTruncDoesNotTouchSharedBlob verifies that truncating a
// CAS-served file through the mount (Linux truncates even on
// O_RDONLY|O_TRUNC) never modifies the shared blob in the local CAS
// store: the truncation must land in a private upper copy.
func TestOpenTruncDoesNotTouchSharedBlob(t *testing.T) {
	content := []byte("shared blob content")
	m := mountRemoteTree(t, map[string][]byte{"blob.txt": content}, nil)

	p := filepath.Join(m.MountDir, "blob.txt")
	// Read once so the blob lands in the local CAS store.
	if _, err := os.ReadFile(p); err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_TRUNC, 0)
	if err == nil {
		_ = syscall.Close(fd)
	}

	// The mount view is now truncated, backed by an upper copy.
	if got, err := os.ReadFile(p); err != nil {
		t.Errorf("ReadFile after O_RDONLY|O_TRUNC: %v", err)
	} else if len(got) != 0 {
		t.Errorf("mount content after O_TRUNC = %q, want empty", got)
	}

	// The blob in the shared store must be intact.
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	blobPath := filepath.Join(m.CASRoot, hash[:2], hash[2:])
	got, err := os.ReadFile(blobPath)
	if err != nil {
		t.Fatalf("ReadFile(store blob): %v", err)
	}
	if string(got) != string(content) {
		t.Errorf("store blob = %q, want %q", got, content)
	}
}

// TestWriteOnlyOpenFailsWhenFetchFails verifies that a non-truncating
// write-only open of a CAS-backed file whose bytes cannot be fetched
// fails instead of silently replacing the file with empty content.
func TestWriteOnlyOpenFailsWhenFetchFails(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true})

	// Register a file whose blob is missing from the mock CAS, so any
	// fetch fails.
	content := []byte("unavailable content")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	if err := m.VFS.RegisterFile(t.Context(), "broken.o", hash, int64(len(content)), false); err != nil {
		t.Fatalf("RegisterFile: %v", err)
	}

	p := filepath.Join(m.MountDir, "broken.o")
	// The open itself may succeed (the kernel splits O_TRUNC opens into
	// open plus truncate, so truncation intent is unknowable here), but
	// writing without a prior truncate must fail: untouched offsets
	// would need the unavailable original bytes.
	fd, err := syscall.Open(p, syscall.O_WRONLY, 0)
	if err == nil {
		if _, werr := syscall.Write(fd, []byte("y")); werr == nil {
			t.Errorf("write succeeded although the content is unavailable")
		}
		_ = syscall.Close(fd)
	}
	// No fabricated empty file may exist in upper.
	if _, err := os.Stat(filepath.Join(m.UpperDir, "broken.o")); !os.IsNotExist(err) {
		t.Errorf("upper file exists after non-truncating open/close: %v", err)
	}

	// With O_TRUNC the old content is explicitly discarded: the open
	// succeeds and writes work.
	fd, err = syscall.Open(p, syscall.O_WRONLY|syscall.O_TRUNC, 0)
	if err != nil {
		t.Fatalf("O_WRONLY|O_TRUNC open: %v", err)
	}
	if _, err := syscall.Write(fd, []byte("x")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := syscall.Close(fd); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got, err := os.ReadFile(p); err != nil || string(got) != "x" {
		t.Errorf("content after truncating rewrite: got %q, %v; want %q", got, err, "x")
	}
}
