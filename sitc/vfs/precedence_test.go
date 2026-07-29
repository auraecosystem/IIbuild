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

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// putMockProto marshals a proto into the mock CAS and returns its digest.
func putMockProto(t *testing.T, mockDir string, m proto.Message) *rpb.Digest {
	t.Helper()
	raw, err := proto.Marshal(m)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(mockDir, hash), raw, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return &rpb.Digest{Hash: hash, SizeBytes: int64(len(raw))}
}

// TestLookupUpperPrecedesRemote verifies the documented layer order: an
// upper entry must win over a remote entry of the same name even when the
// types differ, both in lookup and in readdir.
func TestLookupUpperPrecedesRemote(t *testing.T) {
	// The remote tree serves three regular files.
	tmp := t.TempDir()
	mockDir := filepath.Join(tmp, "mock-tree")
	if err := os.MkdirAll(mockDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	remoteContent := []byte("remote bytes")
	sum := sha256.Sum256(remoteContent)
	blobHash := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(mockDir, blobHash), remoteContent, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	blobDigest := &rpb.Digest{Hash: blobHash, SizeBytes: int64(len(remoteContent))}
	root := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "as_symlink", Digest: blobDigest},
			{Name: "as_dir", Digest: blobDigest},
			{Name: "as_file", Digest: blobDigest},
		},
	}
	rd := putMockProto(t, mockDir, root)

	m := vfstest.Mount(t, vfstest.Options{
		MockCAS:    true,
		RootDigest: digest.Digest{Hash: rd.Hash, SizeBytes: rd.SizeBytes},
	})
	// The vfstest mock dir must serve the tree blobs.
	entries, err := os.ReadDir(mockDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if err := os.Link(filepath.Join(mockDir, e.Name()), filepath.Join(m.MockDir, e.Name())); err != nil {
			t.Fatalf("Link: %v", err)
		}
	}

	// Copy-ups persisted in the upper layer from an earlier session:
	// the same names exist with different types or content.
	upperContent := []byte("upper bytes, persisted copy-up")
	if err := os.Symlink("sym-target", filepath.Join(m.UpperDir, "as_symlink")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := os.Mkdir(filepath.Join(m.UpperDir, "as_dir"), 0755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.UpperDir, "as_file"), upperContent, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Lookup must follow upper-layer semantics.
	if fi, err := os.Lstat(filepath.Join(m.MountDir, "as_symlink")); err != nil {
		t.Errorf("Lstat as_symlink: %v", err)
	} else if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("as_symlink mode = %v, want symlink", fi.Mode())
	}
	if fi, err := os.Lstat(filepath.Join(m.MountDir, "as_dir")); err != nil {
		t.Errorf("Lstat as_dir: %v", err)
	} else if !fi.IsDir() {
		t.Errorf("as_dir mode = %v, want directory", fi.Mode())
	}
	if got, err := os.ReadFile(filepath.Join(m.MountDir, "as_file")); err != nil {
		t.Errorf("ReadFile as_file: %v", err)
	} else if string(got) != string(upperContent) {
		t.Errorf("as_file content = %q, want %q", got, upperContent)
	}
	if fi, err := os.Lstat(filepath.Join(m.MountDir, "as_file")); err != nil {
		t.Errorf("Lstat as_file: %v", err)
	} else if got, want := fi.Size(), int64(len(upperContent)); got != want {
		t.Errorf("as_file size = %d, want %d", got, want)
	}
}

// TestReaddirUpperPrecedesRemote verifies that readdir reports the upper
// layer's entry type when a name exists in both layers. It uses a fresh
// mount so no inode is instantiated before the readdir.
func TestReaddirUpperPrecedesRemote(t *testing.T) {
	tmp := t.TempDir()
	mockDir := filepath.Join(tmp, "mock-tree")
	if err := os.MkdirAll(mockDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	remoteContent := []byte("remote bytes")
	sum := sha256.Sum256(remoteContent)
	blobHash := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(mockDir, blobHash), remoteContent, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	root := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "shadowed", Digest: &rpb.Digest{Hash: blobHash, SizeBytes: int64(len(remoteContent))}},
		},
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

	if err := os.Symlink("sym-target", filepath.Join(m.UpperDir, "shadowed")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	got, err := os.ReadDir(m.MountDir)
	if err != nil {
		t.Fatalf("ReadDir(mount): %v", err)
	}
	found := false
	for _, e := range got {
		if e.Name() != "shadowed" {
			continue
		}
		found = true
		if e.Type()&os.ModeSymlink == 0 {
			t.Errorf("readdir type of shadowed = %v, want symlink", e.Type())
		}
	}
	if !found {
		t.Errorf("readdir did not list shadowed")
	}
}
