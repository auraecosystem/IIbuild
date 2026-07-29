// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestGetxattrShortBuffer verifies the getxattr contract: a nil buffer
// probes the size, a large buffer returns the digest, and an undersized
// buffer fails with ERANGE instead of returning truncated hash data.
func TestGetxattrShortBuffer(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})

	p := filepath.Join(m.MountDir, "x.txt")
	if err := os.WriteFile(p, []byte("some content"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Size probe.
	n, err := unix.Getxattr(p, "user.sha256", nil)
	if err != nil {
		t.Fatalf("Getxattr(nil): %v", err)
	}
	if n != 64 {
		t.Errorf("Getxattr(nil) size = %d, want 64", n)
	}

	// Full read.
	buf := make([]byte, 128)
	n, err = unix.Getxattr(p, "user.sha256", buf)
	if err != nil {
		t.Fatalf("Getxattr(128): %v", err)
	}
	if n != 64 {
		t.Errorf("Getxattr(128) size = %d, want 64", n)
	}

	// Undersized buffer: ERANGE, no truncated data.
	small := make([]byte, 10)
	if _, err := unix.Getxattr(p, "user.sha256", small); err != unix.ERANGE {
		t.Errorf("Getxattr(10) = %v, want ERANGE", err)
	}
}

// TestFallocateInvalidatesDigest verifies that a successful fallocate
// clears the cached digest: extension and hole punching change the bytes,
// so a later xattr query must not serve the old hash.
func TestFallocateInvalidatesDigest(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})

	p := filepath.Join(m.MountDir, "fa.bin")
	if err := os.WriteFile(p, []byte("hello"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	buf := make([]byte, 128)
	n, err := unix.Getxattr(p, "user.sha256", buf)
	if err != nil {
		t.Fatalf("Getxattr: %v", err)
	}
	digest1 := string(buf[:n])

	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if err := unix.Fallocate(int(f.Fd()), 0, 0, 100); err != nil {
		t.Fatalf("Fallocate: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.Size() != 100 {
		t.Errorf("size after fallocate = %d, want 100", fi.Size())
	}

	n, err = unix.Getxattr(p, "user.sha256", buf)
	if err != nil {
		t.Fatalf("Getxattr after fallocate: %v", err)
	}
	if digest2 := string(buf[:n]); digest2 == digest1 {
		t.Errorf("digest unchanged after extending fallocate: %q", digest2)
	}
}
