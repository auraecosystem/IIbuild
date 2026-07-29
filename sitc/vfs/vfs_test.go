// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// End-to-end tests that only read through the mount. Content is seeded
// directly into the upper directory or served from the mock CAS.

package vfs_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/reapi/reapitest"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestFUSESymlinkFromUpper checks that a symlink placed directly in the upper
// layer shows up through the mount as a symlink to the same target.
func TestFUSESymlinkFromUpper(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	// Pre-create a physical target file and a symlink to it in upperDir.
	// The upper layer is read through on every FUSE op, so populating it
	// after the mount is fine.
	targetFile := "target.txt"
	if err := os.WriteFile(filepath.Join(upperDir, targetFile), []byte("target content"), 0644); err != nil {
		t.Fatalf("Failed to create physical target: %v", err)
	}
	linkFile := "link.txt"
	if err := os.Symlink(targetFile, filepath.Join(upperDir, linkFile)); err != nil {
		t.Fatalf("Failed to create physical symlink: %v", err)
	}

	linkMountPath := filepath.Join(mountDir, linkFile)
	fi, err := os.Lstat(linkMountPath)
	if err != nil {
		t.Fatalf("Failed to lstat symlink via FUSE: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("File mode is %v, expected symlink", fi.Mode())
	}

	gotTarget, err := os.Readlink(linkMountPath)
	if err != nil {
		t.Fatalf("Failed to readlink via FUSE: %v", err)
	}
	if gotTarget != targetFile {
		t.Errorf("Readlink returned %q, want %q", gotTarget, targetFile)
	}

	// Reading the link must follow it to the target.
	content, err := os.ReadFile(linkMountPath)
	if err != nil {
		t.Fatalf("Failed to read symlink content via FUSE: %v", err)
	}
	if string(content) != "target content" {
		t.Errorf("Read content %q, want %q", string(content), "target content")
	}
}

// TestFUSEReadFileFromUpper checks that a file placed directly in the upper
// layer is readable through the mount.
func TestFUSEReadFileFromUpper(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	// Pre-create a physical file in upperDir. The upper layer is read
	// through on every FUSE op, so populating it after the mount is fine.
	filePath := "file.txt"
	content := []byte("hello upper")
	if err := os.WriteFile(filepath.Join(upperDir, filePath), content, 0644); err != nil {
		t.Fatalf("Failed to create physical file in upper: %v", err)
	}

	gotContent, err := os.ReadFile(filepath.Join(mountDir, filePath))
	if err != nil {
		t.Fatalf("Failed to read file via FUSE: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}
}

// TestFUSELazyDirectoryPopulation checks that remote children are only
// instantiated as FUSE inodes on lookup. A readdir must list them without
// building nodes for a whole tree the caller may never touch.
func TestFUSELazyDirectoryPopulation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	fileContent := []byte("remote file content")
	fileDigest, err := fakeRE.Put(ctx, fileContent)
	if err != nil {
		t.Fatalf("Failed to put file to fake CAS: %v", err)
	}

	// A remote directory proto holding that file.
	dirProto := &rpb.Directory{
		Files: []*rpb.FileNode{
			{
				Name: "remote_file.txt",
				Digest: &rpb.Digest{
					Hash:      fileDigest.Hash,
					SizeBytes: fileDigest.SizeBytes,
				},
			},
		},
	}
	dirBytes, err := proto.Marshal(dirProto)
	if err != nil {
		t.Fatalf("Failed to marshal directory proto: %v", err)
	}
	dirDigest, err := fakeRE.Put(ctx, dirBytes)
	if err != nil {
		t.Fatalf("Failed to put directory to fake CAS: %v", err)
	}

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient, RootDigest: digest.Digest{Hash: dirDigest.Hash, SizeBytes: dirDigest.SizeBytes}})
	mountDir := m.MountDir

	// No remote child is instantiated yet.
	initialChildren := m.VFS.Root().Children()
	if len(initialChildren) > 0 {
		t.Errorf("Expected 0 instantiated children initially, got %d: %v", len(initialChildren), initialChildren)
	}

	// Readdir lists the entry but must not instantiate it.
	entries, err := os.ReadDir(mountDir)
	if err != nil {
		t.Fatalf("Failed to ReadDir: %v", err)
	}

	if len(entries) != 1 || entries[0].Name() != "remote_file.txt" {
		t.Fatalf("Unexpected ReadDir entries: %v", entries)
	}

	postReaddirChildren := m.VFS.Root().Children()
	if len(postReaddirChildren) > 0 {
		t.Errorf("Expected 0 instantiated children after ReadDir (lazy), got %d: %v", len(postReaddirChildren), postReaddirChildren)
	}

	// Reading the file goes through Lookup, which instantiates the inode.
	filePath := filepath.Join(mountDir, "remote_file.txt")
	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read file: %v", err)
	}
	if !bytes.Equal(gotContent, fileContent) {
		t.Errorf("File content mismatch: got %q, want %q", gotContent, fileContent)
	}

	finalChildren := m.VFS.Root().Children()
	if len(finalChildren) != 1 {
		t.Errorf("Expected 1 instantiated child after access, got %d: %v", len(finalChildren), finalChildren)
	}
}
