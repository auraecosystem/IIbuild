// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Timestamp updates through the mount.

package vfs_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestUtimeNow verifies that touch-style setattr requests (UTIME_NOW,
// which the kernel sends as FATTR_MTIME|FATTR_MTIME_NOW) set the current
// time and never write the raw, possibly-zero timestamp fields.
func TestUtimeNow(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})

	p := filepath.Join(m.MountDir, "touched.txt")
	if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	dir := filepath.Join(m.MountDir, "toucheddir")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}

	for _, target := range []string{p, dir} {
		ts := []unix.Timespec{
			{Nsec: unix.UTIME_NOW},
			{Nsec: unix.UTIME_NOW},
		}
		before := time.Now().Add(-5 * time.Second)
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, target, ts, 0); err != nil {
			t.Fatalf("UtimesNanoAt(%s): %v", target, err)
		}
		fi, err := os.Lstat(target)
		if err != nil {
			t.Fatalf("Lstat(%s): %v", target, err)
		}
		if fi.ModTime().Before(before) {
			t.Errorf("mtime of %s after UTIME_NOW = %v, want close to now", target, fi.ModTime())
		}
	}
}
