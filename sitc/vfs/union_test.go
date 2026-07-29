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

	"golang.org/x/sys/unix"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/sitc/vfs"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// mountRemoteTree mounts a workspace whose root digest serves the given
// files (name -> content) and empty subdirectories.
func mountRemoteTree(t *testing.T, files map[string][]byte, dirs []string) *vfstest.M {
	t.Helper()
	tmp := t.TempDir()
	mockDir := filepath.Join(tmp, "mock-tree")
	if err := os.MkdirAll(mockDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	root := &rpb.Directory{}
	for name, content := range files {
		sum := sha256.Sum256(content)
		hash := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(mockDir, hash), content, 0644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		root.Files = append(root.Files, &rpb.FileNode{
			Name:   name,
			Digest: &rpb.Digest{Hash: hash, SizeBytes: int64(len(content))},
		})
	}
	for _, name := range dirs {
		root.Directories = append(root.Directories, &rpb.DirectoryNode{
			Name:   name,
			Digest: putMockProto(t, mockDir, &rpb.Directory{}),
		})
	}
	rd := putMockProto(t, mockDir, root)

	m := vfstest.Mount(t, vfstest.Options{
		MockCAS:    true,
		RootDigest: digest.Digest{Hash: rd.Hash, SizeBytes: rd.SizeBytes},
	})
	entries, err := os.ReadDir(mockDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if err := os.Link(filepath.Join(mockDir, e.Name()), filepath.Join(m.MockDir, e.Name())); err != nil {
			t.Fatalf("Link: %v", err)
		}
	}
	return m
}

// TestUnlinkRemoteFileStaysDeleted verifies that unlinking a file served
// from the remote tree writes a tombstone, so the file does not come back
// on the next lookup or readdir.
func TestUnlinkRemoteFileStaysDeleted(t *testing.T) {
	m := mountRemoteTree(t, map[string][]byte{"gone.txt": []byte("remote content")}, nil)

	mountPath := filepath.Join(m.MountDir, "gone.txt")
	if _, err := os.Stat(mountPath); err != nil {
		t.Fatalf("Stat before unlink: %v", err)
	}
	if err := os.Remove(mountPath); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Lstat(mountPath); !os.IsNotExist(err) {
		t.Errorf("Lstat after unlink: got %v, want ENOENT", err)
	}
	entries, err := os.ReadDir(m.MountDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if e.Name() == "gone.txt" {
			t.Errorf("readdir still lists unlinked remote file")
		}
	}
}

// TestRmdirRemoteDirStaysDeleted verifies the same for directories from
// the remote tree.
func TestRmdirRemoteDirStaysDeleted(t *testing.T) {
	m := mountRemoteTree(t, nil, []string{"emptyd"})

	mountPath := filepath.Join(m.MountDir, "emptyd")
	if _, err := os.Stat(mountPath); err != nil {
		t.Fatalf("Stat before rmdir: %v", err)
	}
	if err := os.Remove(mountPath); err != nil {
		t.Fatalf("Rmdir: %v", err)
	}
	if _, err := os.Lstat(mountPath); !os.IsNotExist(err) {
		t.Errorf("Lstat after rmdir: got %v, want ENOENT", err)
	}
}

// TestRenameLowerFileHidesSource verifies that renaming a file that only
// exists in the local lower layer hides the old name: rename must not
// leave both names visible.
func TestRenameLowerFileHidesSource(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})

	if err := os.WriteFile(filepath.Join(m.LowerDir, "src.txt"), []byte("lower content"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	srcPath := filepath.Join(m.MountDir, "src.txt")
	dstPath := filepath.Join(m.MountDir, "dst.txt")
	if err := os.Rename(srcPath, dstPath); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got, err := os.ReadFile(dstPath); err != nil || string(got) != "lower content" {
		t.Errorf("ReadFile(dst): got %q, %v; want %q", got, err, "lower content")
	}
	if _, err := os.Lstat(srcPath); !os.IsNotExist(err) {
		t.Errorf("Lstat(src) after rename: got %v, want ENOENT", err)
	}
}

// TestRenameRemoteFileHidesSource verifies that renaming a file served
// from the remote tree materializes it at the destination and hides the
// old name.
func TestRenameRemoteFileHidesSource(t *testing.T) {
	m := mountRemoteTree(t, map[string][]byte{"rsrc.txt": []byte("remote content")}, nil)

	srcPath := filepath.Join(m.MountDir, "rsrc.txt")
	dstPath := filepath.Join(m.MountDir, "rdst.txt")
	if err := os.Rename(srcPath, dstPath); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got, err := os.ReadFile(dstPath); err != nil || string(got) != "remote content" {
		t.Errorf("ReadFile(dst): got %q, %v; want %q", got, err, "remote content")
	}
	if _, err := os.Lstat(srcPath); !os.IsNotExist(err) {
		t.Errorf("Lstat(src) after rename: got %v, want ENOENT", err)
	}
}

// TestRmdirNonEmptyFails verifies that rmdir of a non-empty directory
// returns ENOTEMPTY instead of recursively deleting the subtree, for
// upper-, lower- and remote-backed directories.
func TestRmdirNonEmptyFails(t *testing.T) {
	// Remote tree: dir "rd" contains one file.
	tmp := t.TempDir()
	mockDir := filepath.Join(tmp, "mock-tree")
	if err := os.MkdirAll(mockDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	content := []byte("inner content")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(mockDir, hash), content, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	sub := &rpb.Directory{
		Files: []*rpb.FileNode{{Name: "inner.txt", Digest: &rpb.Digest{Hash: hash, SizeBytes: int64(len(content))}}},
	}
	root := &rpb.Directory{
		Directories: []*rpb.DirectoryNode{{Name: "rd", Digest: putMockProto(t, mockDir, sub)}},
	}
	rd := putMockProto(t, mockDir, root)

	m := vfstest.Mount(t, vfstest.Options{
		MockCAS:    true,
		RootDigest: digest.Digest{Hash: rd.Hash, SizeBytes: rd.SizeBytes},
	})
	entries, err := os.ReadDir(mockDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if err := os.Link(filepath.Join(mockDir, e.Name()), filepath.Join(m.MockDir, e.Name())); err != nil {
			t.Fatalf("Link: %v", err)
		}
	}

	// Lower-backed dir with a file. Created before the first access
	// through the mount: the lower layer is a static checkout and its
	// entries are cached at first lookup.
	if err := os.MkdirAll(filepath.Join(m.LowerDir, "ld"), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.LowerDir, "ld", "g.txt"), []byte("lower file"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Upper-backed dir with a file, created through the mount.
	if err := os.Mkdir(filepath.Join(m.MountDir, "ud"), 0755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.MountDir, "ud", "f.txt"), []byte("upper file"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	for _, dir := range []string{"ud", "ld", "rd"} {
		mountPath := filepath.Join(m.MountDir, dir)
		if _, err := os.Stat(mountPath); err != nil {
			t.Fatalf("Stat %s: %v", dir, err)
		}
		err := syscall.Rmdir(mountPath)
		if err != syscall.ENOTEMPTY {
			t.Errorf("Rmdir(%s) = %v, want ENOTEMPTY", dir, err)
		}
		// The directory and its contents must still be there.
		got, readErr := os.ReadDir(mountPath)
		if readErr != nil {
			t.Errorf("ReadDir(%s) after failed rmdir: %v", dir, readErr)
		} else if len(got) != 1 {
			t.Errorf("ReadDir(%s) after failed rmdir: %d entries, want 1", dir, len(got))
		}
	}

	// After the last entry is unlinked, rmdir succeeds and sticks.
	if err := os.Remove(filepath.Join(m.MountDir, "rd", "inner.txt")); err != nil {
		t.Fatalf("Remove inner.txt: %v", err)
	}
	if err := os.Remove(filepath.Join(m.MountDir, "rd")); err != nil {
		t.Errorf("Rmdir(rd) after emptying: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(m.MountDir, "rd")); !os.IsNotExist(err) {
		t.Errorf("Lstat(rd) after rmdir: got %v, want ENOENT", err)
	}
}

// TestMkdirAfterRmdirRemovesTombstone verifies that recreating a removed
// lower-layer directory with mkdir clears the stale tombstone, so the new
// directory is visible.
func TestMkdirAfterRmdirRemovesTombstone(t *testing.T) {
	t.Parallel()
	// Zero cache timeouts force every stat through Lookup: the stale
	// tombstone only bites once the kernel dentry is dropped.
	m := vfstest.Mount(t, vfstest.Options{Cache: &vfs.CacheConfig{}})

	if err := os.MkdirAll(filepath.Join(m.LowerDir, "sub"), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	mountPath := filepath.Join(m.MountDir, "sub")
	if _, err := os.Stat(mountPath); err != nil {
		t.Fatalf("Stat before rmdir: %v", err)
	}
	if err := os.Remove(mountPath); err != nil {
		t.Fatalf("Rmdir: %v", err)
	}
	if _, err := os.Lstat(mountPath); !os.IsNotExist(err) {
		t.Fatalf("Lstat after rmdir: got %v, want ENOENT", err)
	}

	if err := os.Mkdir(mountPath, 0755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	fi, err := os.Stat(mountPath)
	if err != nil {
		t.Fatalf("Stat after mkdir: %v", err)
	}
	if !fi.IsDir() {
		t.Errorf("mode after mkdir = %v, want directory", fi.Mode())
	}
	// The recreated directory must be usable.
	if err := os.WriteFile(filepath.Join(mountPath, "f.txt"), []byte("x"), 0644); err != nil {
		t.Errorf("WriteFile in recreated dir: %v", err)
	}
}

// TestRenameFlags verifies renameat2 flag handling: RENAME_NOREPLACE must
// refuse to clobber an existing destination anywhere in the union, and
// RENAME_EXCHANGE (unsupported) must fail without changing anything.
func TestRenameFlags(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})

	// A lower-layer file acts as a union-only destination (no upper copy).
	if err := os.WriteFile(filepath.Join(m.LowerDir, "lowdst.txt"), []byte("lower dest"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	aPath := filepath.Join(m.MountDir, "a.txt")
	bPath := filepath.Join(m.MountDir, "b.txt")
	if err := os.WriteFile(aPath, []byte("content a"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(bPath, []byte("content b"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// NOREPLACE onto an existing upper file: EEXIST, b unchanged.
	err := unix.Renameat2(unix.AT_FDCWD, aPath, unix.AT_FDCWD, bPath, unix.RENAME_NOREPLACE)
	if err != unix.EEXIST {
		t.Errorf("Renameat2(a, b, NOREPLACE) = %v, want EEXIST", err)
	}
	if got, err := os.ReadFile(bPath); err != nil || string(got) != "content b" {
		t.Errorf("b after NOREPLACE: got %q, %v; want %q", got, err, "content b")
	}

	// NOREPLACE onto a lower-layer-only file: EEXIST as well.
	lowPath := filepath.Join(m.MountDir, "lowdst.txt")
	err = unix.Renameat2(unix.AT_FDCWD, aPath, unix.AT_FDCWD, lowPath, unix.RENAME_NOREPLACE)
	if err != unix.EEXIST {
		t.Errorf("Renameat2(a, lowdst, NOREPLACE) = %v, want EEXIST", err)
	}

	// NOREPLACE onto a fresh name: succeeds.
	cPath := filepath.Join(m.MountDir, "c.txt")
	if err := unix.Renameat2(unix.AT_FDCWD, aPath, unix.AT_FDCWD, cPath, unix.RENAME_NOREPLACE); err != nil {
		t.Errorf("Renameat2(a, c, NOREPLACE) = %v, want success", err)
	} else if got, err := os.ReadFile(cPath); err != nil || string(got) != "content a" {
		t.Errorf("c after rename: got %q, %v; want %q", got, err, "content a")
	}

	// EXCHANGE is not implemented: it must fail cleanly and leave both
	// names untouched.
	err = unix.Renameat2(unix.AT_FDCWD, bPath, unix.AT_FDCWD, cPath, unix.RENAME_EXCHANGE)
	if err == nil {
		t.Errorf("Renameat2(b, c, EXCHANGE) succeeded, want error")
	}
	if got, err := os.ReadFile(bPath); err != nil || string(got) != "content b" {
		t.Errorf("b after failed EXCHANGE: got %q, %v; want %q", got, err, "content b")
	}
	if got, err := os.ReadFile(cPath); err != nil || string(got) != "content a" {
		t.Errorf("c after failed EXCHANGE: got %q, %v; want %q", got, err, "content a")
	}
}
