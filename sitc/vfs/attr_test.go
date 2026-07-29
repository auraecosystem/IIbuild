// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/reapi/reapitest"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestLayerAttributes pins the stat attributes served for each union layer
// (remote CAS tree, upper, lower) so refactorings of the node construction
// do not silently change them.
func TestLayerAttributes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// Remote tree: a file, an executable, a symlink and a subdirectory.
	fileContent := []byte("remote file content")
	fileDigest, err := fakeRE.Put(ctx, fileContent)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	emptyDir, err := proto.Marshal(&rpb.Directory{})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	emptyDirDigest, err := fakeRE.Put(ctx, emptyDir)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	rootDir := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "remote.txt", Digest: fileDigest},
			{Name: "remote_exec", Digest: fileDigest, IsExecutable: true},
		},
		Symlinks: []*rpb.SymlinkNode{
			{Name: "remote_link", Target: "remote.txt"},
		},
		Directories: []*rpb.DirectoryNode{
			{Name: "remote_dir", Digest: emptyDirDigest},
		},
	}
	rootBytes, err := proto.Marshal(rootDir)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	rootDigest, err := fakeRE.Put(ctx, rootBytes)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	m := vfstest.Mount(t, vfstest.Options{
		REAPI:      reapiClient,
		RootDigest: digest.FromProto(rootDigest),
	})

	// Upper layer entries.
	if err := os.WriteFile(filepath.Join(m.UpperDir, "upper.txt"), []byte("upper"), 0640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Mkdir(filepath.Join(m.UpperDir, "upper_dir"), 0750); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.Symlink("upper.txt", filepath.Join(m.UpperDir, "upper_link")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	// Lower layer entries.
	if err := os.WriteFile(filepath.Join(m.LowerDir, "lower.txt"), []byte("lower content"), 0604); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Mkdir(filepath.Join(m.LowerDir, "lower_dir"), 0705); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.Symlink("lower.txt", filepath.Join(m.LowerDir, "lower_link")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	stat := func(name string) syscall.Stat_t {
		t.Helper()
		var st syscall.Stat_t
		if err := syscall.Lstat(filepath.Join(m.MountDir, name), &st); err != nil {
			t.Fatalf("Lstat %s: %v", name, err)
		}
		return st
	}

	for _, tc := range []struct {
		name  string
		mode  uint32
		size  int64 // -1 means "do not check"
		nlink uint64
	}{
		// Remote layer: fixed modes, sizes from the Directory proto.
		{"remote.txt", syscall.S_IFREG | 0644, int64(len(fileContent)), 1},
		{"remote_exec", syscall.S_IFREG | 0755, int64(len(fileContent)), 1},
		{"remote_link", syscall.S_IFLNK | 0777, int64(len("remote.txt")), 1},
		{"remote_dir", syscall.S_IFDIR | 0755, -1, 2},
		// Upper layer: modes and link counts from the physical files.
		{"upper.txt", syscall.S_IFREG | 0640, 5, 1},
		{"upper_dir", syscall.S_IFDIR | 0750, -1, 2},
		{"upper_link", syscall.S_IFLNK | 0777, int64(len("upper.txt")), 1},
		// Lower layer: permissions from the physical files, nlink defaults.
		{"lower.txt", syscall.S_IFREG | 0604, 13, 1},
		{"lower_dir", syscall.S_IFDIR | 0705, -1, 2},
		{"lower_link", syscall.S_IFLNK | 0777, int64(len("lower.txt")), 1},
	} {
		st := stat(tc.name)
		if got, want := st.Mode, tc.mode; got != want {
			t.Errorf("%s: mode = %#o, want %#o", tc.name, got, want)
		}
		if tc.size >= 0 {
			if got, want := st.Size, tc.size; got != want {
				t.Errorf("%s: size = %d, want %d", tc.name, got, want)
			}
		}
		if got, want := st.Nlink, tc.nlink; got != want {
			t.Errorf("%s: nlink = %d, want %d", tc.name, got, want)
		}
	}
}
