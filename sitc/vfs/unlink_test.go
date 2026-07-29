// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestUnlinkFailsWhenTombstoneUnwritable deletes a lower-layer file while
// the upper directory is read-only. The tombstone cannot be written, so the
// unlink must fail instead of pretending to succeed and letting the file
// come back on the next lookup.
func TestUnlinkFailsWhenTombstoneUnwritable(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})

	if err := os.MkdirAll(filepath.Join(m.LowerDir, "dir"), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	lowerFile := filepath.Join(m.LowerDir, "dir", "keep.txt")
	if err := os.WriteFile(lowerFile, []byte("keep me"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	mountFile := filepath.Join(m.MountDir, "dir", "keep.txt")
	if _, err := os.Stat(mountFile); err != nil {
		t.Fatalf("Stat before unlink: %v", err)
	}

	// Make the upper layer read-only so the tombstone write must fail.
	if err := os.Chmod(m.UpperDir, 0555); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(m.UpperDir, 0755) })

	if err := os.Remove(mountFile); err == nil {
		t.Errorf("Remove succeeded although the tombstone could not be written")
	}

	// The file must still be visible and readable.
	got, err := os.ReadFile(mountFile)
	if err != nil {
		t.Fatalf("ReadFile after failed unlink: %v", err)
	}
	if string(got) != "keep me" {
		t.Errorf("content = %q, want %q", got, "keep me")
	}
}
