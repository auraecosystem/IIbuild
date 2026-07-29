// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestCreatePathsPreserveRequestedMode checks that Create, Mkdir and Mknod
// materialize the mode the kernel asked for, rather than filtering it through
// the daemon's own umask a second time.
//
// The kernel already applies the caller's umask before sending the request:
// sitc does not negotiate FUSE_DONT_MASK, and the go-fuse bridge drops
// input.Umask anyway, so it could not honor it. The handlers are called
// directly rather than through the mount, because going through the kernel
// would apply this process's umask on the way in as well, and masking twice
// with the same mask is idempotent, which would hide the bug.
//
// It runs in a subprocess because umask is process-global and changing it in
// the main test process would race unrelated tests.
func TestCreatePathsPreserveRequestedMode(t *testing.T) {
	const helperEnv = "SITC_VFS_CREATE_UMASK_HELPER"
	if os.Getenv(helperEnv) != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCreatePathsPreserveRequestedMode$")
		cmd.Env = append(os.Environ(), helperEnv+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restrictive-umask helper: %v\n%s", err, output)
		}
		return
	}

	// Both are broader than umask 0077 permits, so every creation path has
	// to restore the requested mode explicitly.
	const wantFileMode = 0666
	const wantDirMode = 0777

	oldUmask := syscall.Umask(0077)
	defer syscall.Umask(oldUmask)

	m := vfstest.Mount(t, vfstest.Options{})
	root := m.VFS.Root()

	checkMode := func(t *testing.T, name string, want os.FileMode) {
		t.Helper()
		info, err := os.Lstat(filepath.Join(m.UpperDir, name))
		if err != nil {
			t.Fatalf("Lstat(upper/%s): %v", name, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s upper mode = %#o, want %#o", name, got, want)
		}
	}

	t.Run("create", func(t *testing.T) {
		var out fuse.EntryOut
		_, fh, _, errno := root.Create(t.Context(), "created.txt", syscall.O_RDWR, syscall.S_IFREG|wantFileMode, &out)
		if errno != 0 {
			t.Fatalf("Create: %v", errno)
		}
		if releaser, ok := fh.(fs.FileReleaser); ok {
			_ = releaser.Release(t.Context())
		}
		checkMode(t, "created.txt", wantFileMode)
		// Create reports the attributes it read back from the new file.
		if got := out.Mode & 07777; got != wantFileMode {
			t.Errorf("Create reported mode %#o, want %#o", got, wantFileMode)
		}
	})

	t.Run("mkdir", func(t *testing.T) {
		var out fuse.EntryOut
		if _, errno := root.Mkdir(t.Context(), "made", syscall.S_IFDIR|wantDirMode, &out); errno != 0 {
			t.Fatalf("Mkdir: %v", errno)
		}
		checkMode(t, "made", wantDirMode)
	})

	t.Run("mknod_fifo", func(t *testing.T) {
		var out fuse.EntryOut
		if _, errno := root.Mknod(t.Context(), "fifo", syscall.S_IFIFO|wantFileMode, 0, &out); errno != 0 {
			t.Fatalf("Mknod: %v", errno)
		}
		checkMode(t, "fifo", wantFileMode)
	})

	// Creating the target with mkdir(2) rather than MkdirAll also restores
	// EEXIST, which MkdirAll on the target used to swallow.
	t.Run("existing_directory_is_eexist", func(t *testing.T) {
		var out fuse.EntryOut
		if _, errno := root.Mkdir(t.Context(), "made", syscall.S_IFDIR|wantDirMode, &out); errno != syscall.EEXIST {
			t.Errorf("Mkdir over an existing directory = %v, want EEXIST", errno)
		}
	})
}

// TestMkdirIntermediatePreservesLowerMode checks that an upper directory
// created implicitly to hold a new child retains the mode of the lower
// directory it represents instead of receiving a neutral scaffolding mode.
func TestMkdirIntermediatePreservesLowerMode(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{})
	if err := os.Mkdir(filepath.Join(m.LowerDir, "deep"), 0755); err != nil {
		t.Fatalf("Mkdir(lower/deep): %v", err)
	}
	if err := os.Chmod(filepath.Join(m.LowerDir, "deep"), 0711); err != nil {
		t.Fatalf("Chmod(lower/deep): %v", err)
	}

	// The child mode differs from the lower parent mode so accidental reuse
	// of either mode is visible.
	if err := os.Mkdir(filepath.Join(m.MountDir, "deep", "child"), 0700); err != nil {
		t.Fatalf("Mkdir(mount/deep/child): %v", err)
	}

	info, err := os.Lstat(filepath.Join(m.UpperDir, "deep"))
	if err != nil {
		t.Fatalf("Lstat(upper/deep): %v", err)
	}
	if got := info.Mode().Perm(); got != 0711 {
		t.Errorf("intermediate upper/deep mode = %#o, want 0711", got)
	}
	child, err := os.Lstat(filepath.Join(m.UpperDir, "deep", "child"))
	if err != nil {
		t.Fatalf("Lstat(upper/deep/child): %v", err)
	}
	if got := child.Mode().Perm(); got != 0700 {
		t.Errorf("upper/deep/child mode = %#o, want 0700", got)
	}
}
