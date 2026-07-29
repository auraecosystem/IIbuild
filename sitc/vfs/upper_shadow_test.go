// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/sitc/vfs"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// mountNestedRemoteTree mounts a workspace whose root digest serves
// dir/file trees (path "sub/name" -> content).
func mountNestedRemoteTree(t *testing.T, subdirs map[string]map[string][]byte) *vfstest.M {
	t.Helper()
	tmp := t.TempDir()
	mockDir := filepath.Join(tmp, "mock-tree")
	if err := os.MkdirAll(mockDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	root := &rpb.Directory{}
	for sub, files := range subdirs {
		subProto := &rpb.Directory{}
		for name, content := range files {
			sum := sha256.Sum256(content)
			hash := hex.EncodeToString(sum[:])
			if err := os.WriteFile(filepath.Join(mockDir, hash), content, 0644); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			subProto.Files = append(subProto.Files, &rpb.FileNode{
				Name:   name,
				Digest: &rpb.Digest{Hash: hash, SizeBytes: int64(len(content))},
			})
		}
		root.Directories = append(root.Directories, &rpb.DirectoryNode{
			Name:   sub,
			Digest: putMockProto(t, mockDir, subProto),
		})
	}
	rd := putMockProto(t, mockDir, root)

	m := vfstest.Mount(t, vfstest.Options{
		MockCAS:    true,
		RootDigest: digest.Digest{Hash: rd.Hash, SizeBytes: rd.SizeBytes},
		Cache:      &vfs.CacheConfig{},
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

// TestUpperDirPreservesRemoteChildren simulates a restart over a retained
// upper directory: a previous session wrote upper/src/local.txt. The
// remote children of src must still be visible in the merged view.
func TestUpperDirPreservesRemoteChildren(t *testing.T) {
	remoteContent := []byte("remote keep content")
	m := mountNestedRemoteTree(t, map[string]map[string][]byte{
		"src": {"keep.txt": remoteContent},
	})

	// Persisted upper state from an earlier session, created before any
	// access instantiates src.
	if err := os.MkdirAll(filepath.Join(m.UpperDir, "src"), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	localContent := []byte("local upper content")
	if err := os.WriteFile(filepath.Join(m.UpperDir, "src", "local.txt"), localContent, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if got, err := os.ReadFile(filepath.Join(m.MountDir, "src", "keep.txt")); err != nil || string(got) != string(remoteContent) {
		t.Errorf("remote child: got %q, %v; want %q", got, err, remoteContent)
	}
	if got, err := os.ReadFile(filepath.Join(m.MountDir, "src", "local.txt")); err != nil || string(got) != string(localContent) {
		t.Errorf("upper child: got %q, %v; want %q", got, err, localContent)
	}

	names := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(m.MountDir, "src"))
	if err != nil {
		t.Fatalf("ReadDir(src): %v", err)
	}
	for _, e := range entries {
		names[e.Name()] = true
	}
	if !names["keep.txt"] || !names["local.txt"] {
		t.Errorf("ReadDir(src) = %v, want keep.txt and local.txt", names)
	}
}

// TestRegisterIntoRemoteDirPreservesChildren verifies that a registration
// whose parent directory exists remotely but is not yet instantiated does
// not shadow the remote directory contents.
func TestRegisterIntoRemoteDirPreservesChildren(t *testing.T) {
	remoteContent := []byte("remote keep content")
	m := mountNestedRemoteTree(t, map[string]map[string][]byte{
		"src": {"keep.txt": remoteContent},
	})

	// Register a build output into src before anything touches the mount.
	res := m.VFS.RegisterFiles(t.Context(), []vfs.FileRegistration{{
		Path: "src/new.o",
		Hash: seedBlob(t, m.MockDir, []byte("new output")),
		Size: int64(len("new output")),
	}})
	if res[0].Err != nil || !res[0].Injected {
		t.Fatalf("RegisterFiles: err=%v injected=%t", res[0].Err, res[0].Injected)
	}

	if got, err := os.ReadFile(filepath.Join(m.MountDir, "src", "keep.txt")); err != nil || string(got) != string(remoteContent) {
		t.Errorf("remote child after registration: got %q, %v; want %q", got, err, remoteContent)
	}
	if got, err := os.ReadFile(filepath.Join(m.MountDir, "src", "new.o")); err != nil || string(got) != "new output" {
		t.Errorf("registered child: got %q, %v; want %q", got, err, "new output")
	}
}

// TestMkdirAfterRmdirRemoteDirStaysEmpty guards the deletion semantics:
// removing a remote-backed directory and recreating it with mkdir must
// yield an empty directory, not resurrect the old remote children.
func TestMkdirAfterRmdirRemoteDirStaysEmpty(t *testing.T) {
	m := mountNestedRemoteTree(t, map[string]map[string][]byte{
		"rd": {"inner.txt": []byte("inner content")},
	})

	if err := os.Remove(filepath.Join(m.MountDir, "rd", "inner.txt")); err != nil {
		t.Fatalf("Remove(inner.txt): %v", err)
	}
	if err := os.Remove(filepath.Join(m.MountDir, "rd")); err != nil {
		t.Fatalf("Rmdir(rd): %v", err)
	}
	if err := os.Mkdir(filepath.Join(m.MountDir, "rd"), 0755); err != nil {
		t.Fatalf("Mkdir(rd): %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(m.MountDir, "rd"))
	if err != nil {
		t.Fatalf("ReadDir(rd): %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("recreated rd has %d entries (%v), want 0", len(entries), entries)
	}
	if _, err := os.Lstat(filepath.Join(m.MountDir, "rd", "inner.txt")); !os.IsNotExist(err) {
		t.Errorf("Lstat(inner.txt) after recreate: got %v, want ENOENT", err)
	}
}

// TestMkdirAfterRmdirLowerDirStaysEmpty is the lower-layer counterpart of
// TestMkdirAfterRmdirRemoteDirStaysEmpty: removing a lower-backed
// directory and recreating it with mkdir must yield an empty directory,
// including for nested recreated subdirectories.
func TestMkdirAfterRmdirLowerDirStaysEmpty(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{Cache: &vfs.CacheConfig{}})

	// Lower fixtures must exist before the first access through the
	// mount (the lower entry cache fills at first lookup).
	if err := os.MkdirAll(filepath.Join(m.LowerDir, "rd", "sub"), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.LowerDir, "rd", "inner.txt"), []byte("inner"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.LowerDir, "rd", "sub", "deep.txt"), []byte("deep"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := os.Remove(filepath.Join(m.MountDir, "rd", "inner.txt")); err != nil {
		t.Fatalf("Remove(inner.txt): %v", err)
	}
	if err := os.Remove(filepath.Join(m.MountDir, "rd", "sub", "deep.txt")); err != nil {
		t.Fatalf("Remove(deep.txt): %v", err)
	}
	if err := os.Remove(filepath.Join(m.MountDir, "rd", "sub")); err != nil {
		t.Fatalf("Rmdir(sub): %v", err)
	}
	if err := os.Remove(filepath.Join(m.MountDir, "rd")); err != nil {
		t.Fatalf("Rmdir(rd): %v", err)
	}

	if err := os.Mkdir(filepath.Join(m.MountDir, "rd"), 0755); err != nil {
		t.Fatalf("Mkdir(rd): %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(m.MountDir, "rd"))
	if err != nil {
		t.Fatalf("ReadDir(rd): %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("recreated rd has %d entries (%v), want 0", len(entries), entries)
	}
	if _, err := os.Lstat(filepath.Join(m.MountDir, "rd", "inner.txt")); !os.IsNotExist(err) {
		t.Errorf("Lstat(inner.txt) after recreate: got %v, want ENOENT", err)
	}

	// A recreated nested directory must be empty as well.
	if err := os.Mkdir(filepath.Join(m.MountDir, "rd", "sub"), 0755); err != nil {
		t.Fatalf("Mkdir(rd/sub): %v", err)
	}
	entries, err = os.ReadDir(filepath.Join(m.MountDir, "rd", "sub"))
	if err != nil {
		t.Fatalf("ReadDir(rd/sub): %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("recreated rd/sub has %d entries (%v), want 0", len(entries), entries)
	}
	if _, err := os.Lstat(filepath.Join(m.MountDir, "rd", "sub", "deep.txt")); !os.IsNotExist(err) {
		t.Errorf("Lstat(deep.txt) after recreate: got %v, want ENOENT", err)
	}
}
