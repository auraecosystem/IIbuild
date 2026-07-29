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

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/sitc/cas"
	"go.chromium.org/build/sitc/vfs"
)

const testScaffoldInnerMode = 0731

type scaffoldFixture struct {
	rawFS fuse.RawFileSystem
	upper string
	lower string
	inner *vfs.VirtualDir
}

func newScaffoldFixture(t *testing.T, outerMode uint32, existingUpperOuter *os.FileMode, lowerFiles map[string][]byte) *scaffoldFixture {
	t.Helper()
	root := t.TempDir()
	lower := filepath.Join(root, "lower")
	upper := filepath.Join(root, "upper")
	if err := os.MkdirAll(filepath.Join(lower, "outer", "inner"), 0700); err != nil {
		t.Fatalf("MkdirAll(lower): %v", err)
	}
	if err := os.Chmod(filepath.Join(lower, "outer"), os.FileMode(outerMode)); err != nil {
		t.Fatalf("Chmod(lower/outer): %v", err)
	}
	if err := os.Chmod(filepath.Join(lower, "outer", "inner"), testScaffoldInnerMode); err != nil {
		t.Fatalf("Chmod(lower/outer/inner): %v", err)
	}
	for name, content := range lowerFiles {
		if err := os.WriteFile(filepath.Join(lower, "outer", "inner", name), content, 0644); err != nil {
			t.Fatalf("WriteFile(lower/%s): %v", name, err)
		}
	}
	t.Cleanup(func() {
		// Restore owner access before TempDir's cleanup; restrictive source
		// and scaffold modes such as 0511 are intentional test data.
		_ = os.Chmod(filepath.Join(lower, "outer"), 0700)
		_ = os.Chmod(filepath.Join(lower, "outer", "inner"), 0700)
		_ = os.Chmod(filepath.Join(upper, "outer"), 0700)
		_ = os.Chmod(filepath.Join(upper, "outer", "inner"), 0700)
	})
	if err := os.Mkdir(upper, 0700); err != nil {
		t.Fatalf("Mkdir(upper): %v", err)
	}
	if existingUpperOuter != nil {
		if err := os.Mkdir(filepath.Join(upper, "outer"), *existingUpperOuter); err != nil {
			t.Fatalf("Mkdir(upper/outer): %v", err)
		}
		if err := os.Chmod(filepath.Join(upper, "outer"), *existingUpperOuter); err != nil {
			t.Fatalf("Chmod(upper/outer): %v", err)
		}
	}

	v := vfs.New(vfs.Config{UpperDir: upper, LocalLower: lower})
	rawFS := fs.NewNodeFS(v.Root(), v.FSOptions(fuse.MountOptions{}))
	outer, _ := lookupTestDir(t, v.Root(), "outer")
	inner, _ := lookupTestDir(t, outer, "inner")
	return &scaffoldFixture{
		rawFS: rawFS, upper: upper, lower: lower, inner: inner,
	}
}

func lookupTestDir(t *testing.T, parent *vfs.VirtualDir, name string) (*vfs.VirtualDir, uint32) {
	t.Helper()
	var out fuse.EntryOut
	inode, errno := parent.Lookup(t.Context(), name, &out)
	if errno != 0 {
		t.Fatalf("Lookup(%s): %v", name, errno)
	}
	dir, ok := inode.Operations().(*vfs.VirtualDir)
	if !ok {
		t.Fatalf("Lookup(%s) operations = %T, want *vfs.VirtualDir", name, inode.Operations())
	}
	return dir, out.Mode & 07777
}

func lookupTestFile(t *testing.T, parent *vfs.VirtualDir, name string) *vfs.VirtualFileNode {
	t.Helper()
	inode := lookupTestNode(t, parent, name)
	file, ok := inode.Operations().(*vfs.VirtualFileNode)
	if !ok {
		t.Fatalf("Lookup(%s) operations = %T, want *vfs.VirtualFileNode", name, inode.Operations())
	}
	return file
}

func lookupTestNode(t *testing.T, parent *vfs.VirtualDir, name string) *fs.Inode {
	t.Helper()
	var out fuse.EntryOut
	inode, errno := parent.Lookup(t.Context(), name, &out)
	if errno != 0 {
		t.Fatalf("Lookup(%s): %v", name, errno)
	}
	return inode
}

func checkPhysicalDirMode(t *testing.T, path string, want uint32) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat(%s): %v", path, err)
	}
	if got := uint32(info.Mode().Perm()); got != want&0777 {
		t.Errorf("%s physical mode = %#o, want %#o", path, got, want&0777)
	}
}

func checkFreshScaffoldModes(t *testing.T, f *scaffoldFixture, wantOuter uint32) {
	t.Helper()
	fresh := vfs.New(vfs.Config{UpperDir: f.upper, LocalLower: f.lower})
	rawFS := fs.NewNodeFS(fresh.Root(), fresh.FSOptions(fuse.MountOptions{}))
	outer, gotOuter := lookupTestDir(t, fresh.Root(), "outer")
	_, gotInner := lookupTestDir(t, outer, "inner")
	if gotOuter != wantOuter&07777 {
		t.Errorf("fresh outer mode = %#o, want %#o", gotOuter, wantOuter&07777)
	}
	if gotInner != testScaffoldInnerMode {
		t.Errorf("fresh inner mode = %#o, want %#o", gotInner, testScaffoldInnerMode)
	}
	// Keep both bridges reachable until every inode operation above has
	// completed; NewNodeFS is sufficient and does not require /dev/fuse.
	_ = f.rawFS
	_ = rawFS
}

// TestCreateHandlersPreserveScaffoldModes verifies that every handler which
// creates an upper parent preserves the modes of all lower-only ancestors.
// Each handler gets an isolated tree so one call cannot scaffold the path for
// another and accidentally make its test pass.
func TestCreateHandlersPreserveScaffoldModes(t *testing.T) {
	const outerMode = 0711

	operations := map[string]func(*testing.T, *vfs.VirtualDir){
		"create": func(t *testing.T, parent *vfs.VirtualDir) {
			var out fuse.EntryOut
			_, fh, _, errno := parent.Create(t.Context(), "target", syscall.O_RDWR, syscall.S_IFREG|0644, &out)
			if errno != 0 {
				t.Fatalf("Create: %v", errno)
			}
			if releaser, ok := fh.(fs.FileReleaser); ok {
				_ = releaser.Release(t.Context())
			}
		},
		"mkdir": func(t *testing.T, parent *vfs.VirtualDir) {
			var out fuse.EntryOut
			if _, errno := parent.Mkdir(t.Context(), "target", syscall.S_IFDIR|0750, &out); errno != 0 {
				t.Fatalf("Mkdir: %v", errno)
			}
		},
		"mknod_fifo": func(t *testing.T, parent *vfs.VirtualDir) {
			var out fuse.EntryOut
			if _, errno := parent.Mknod(t.Context(), "target", syscall.S_IFIFO|0600, 0, &out); errno != 0 {
				t.Fatalf("Mknod: %v", errno)
			}
		},
		"symlink": func(t *testing.T, parent *vfs.VirtualDir) {
			var out fuse.EntryOut
			if _, errno := parent.Symlink(t.Context(), "destination", "target", &out); errno != 0 {
				t.Fatalf("Symlink: %v", errno)
			}
		},
	}

	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			f := newScaffoldFixture(t, outerMode, nil, nil)
			operation(t, f.inner)
			checkPhysicalDirMode(t, filepath.Join(f.upper, "outer"), outerMode)
			checkPhysicalDirMode(t, filepath.Join(f.upper, "outer", "inner"), testScaffoldInnerMode)
			checkFreshScaffoldModes(t, f, outerMode)
		})
	}
}

// TestScaffoldTraverseOnlyAncestor keeps backing directories operational even
// when a lower ancestor is only traversable. Mirroring 0511 physically before
// creating inner would make the representation step fail with EACCES.
func TestScaffoldTraverseOnlyAncestor(t *testing.T) {
	const outerMode = 0511
	f := newScaffoldFixture(t, outerMode, nil, nil)
	var out fuse.EntryOut
	if _, errno := f.inner.Symlink(t.Context(), "destination", "target", &out); errno != 0 {
		t.Fatalf("Symlink beneath traverse-only ancestor: %v", errno)
	}
	checkPhysicalDirMode(t, filepath.Join(f.upper, "outer"), outerMode)
	checkFreshScaffoldModes(t, f, outerMode)
}

// TestScaffoldLeavesExistingUpperAncestorUntouched verifies that a pre-existing
// upper remains authoritative while a lower-only descendant is materialized.
func TestScaffoldLeavesExistingUpperAncestorUntouched(t *testing.T) {
	const outerMode = 0711
	existingMode := os.FileMode(0700)
	f := newScaffoldFixture(t, outerMode, &existingMode, nil)
	var out fuse.EntryOut
	if _, errno := f.inner.Symlink(t.Context(), "destination", "target", &out); errno != 0 {
		t.Fatalf("Symlink beneath existing upper: %v", errno)
	}
	checkPhysicalDirMode(t, filepath.Join(f.upper, "outer"), uint32(existingMode))
	checkPhysicalDirMode(t, filepath.Join(f.upper, "outer", "inner"), testScaffoldInnerMode)
	checkFreshScaffoldModes(t, f, uint32(existingMode))
}

// TestFileCopyUpPreservesScaffoldModes covers the two file materialization
// paths: Setattr uses copyUpLocked, while Open has its own copy-up flow.
func TestFileCopyUpPreservesScaffoldModes(t *testing.T) {
	const outerMode = 0711
	content := []byte("lower content")

	operations := map[string]func(*testing.T, *vfs.VirtualFileNode){
		"setattr": func(t *testing.T, file *vfs.VirtualFileNode) {
			var in fuse.SetAttrIn
			in.Valid = fuse.FATTR_SIZE
			in.Size = 3
			var out fuse.AttrOut
			if errno := file.Setattr(t.Context(), nil, &in, &out); errno != 0 {
				t.Fatalf("Setattr: %v", errno)
			}
		},
		"open": func(t *testing.T, file *vfs.VirtualFileNode) {
			fh, _, errno := file.Open(t.Context(), syscall.O_RDWR)
			if errno != 0 {
				t.Fatalf("Open(O_RDWR): %v", errno)
			}
			if releaser, ok := fh.(fs.FileReleaser); ok {
				_ = releaser.Release(t.Context())
			}
		},
		"truncating_open": func(t *testing.T, file *vfs.VirtualFileNode) {
			fh, _, errno := file.Open(t.Context(), syscall.O_WRONLY|syscall.O_TRUNC)
			if errno != 0 {
				t.Fatalf("Open(O_WRONLY|O_TRUNC): %v", errno)
			}
			if releaser, ok := fh.(fs.FileReleaser); ok {
				_ = releaser.Release(t.Context())
			}
		},
	}

	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			f := newScaffoldFixture(t, outerMode, nil, map[string][]byte{"file": content})
			operation(t, lookupTestFile(t, f.inner, "file"))
			checkPhysicalDirMode(t, filepath.Join(f.upper, "outer"), outerMode)
			checkPhysicalDirMode(t, filepath.Join(f.upper, "outer", "inner"), testScaffoldInnerMode)
			checkFreshScaffoldModes(t, f, outerMode)
		})
	}
}

// TestRenamePreservesScaffoldModes checks both source materialization and a
// missing upper destination parent in one rename.
func TestRenamePreservesScaffoldModes(t *testing.T) {
	const sourceMode = 0731
	const destinationMode = 0713
	for _, sourceKind := range []string{"local_file", "cas_file", "symlink"} {
		t.Run(sourceKind, func(t *testing.T) {
			root := t.TempDir()
			lower := filepath.Join(root, "lower")
			upper := filepath.Join(root, "upper")
			for name, mode := range map[string]uint32{"source": sourceMode, "destination": destinationMode} {
				path := filepath.Join(lower, name)
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatalf("MkdirAll(lower/%s): %v", name, err)
				}
				if err := os.Chmod(path, os.FileMode(mode)); err != nil {
					t.Fatalf("Chmod(lower/%s): %v", name, err)
				}
			}
			if err := os.Mkdir(upper, 0700); err != nil {
				t.Fatalf("Mkdir(upper): %v", err)
			}
			t.Cleanup(func() {
				for _, base := range []string{lower, upper} {
					_ = os.Chmod(filepath.Join(base, "source"), 0700)
					_ = os.Chmod(filepath.Join(base, "destination"), 0700)
				}
			})

			var store *cas.Store
			var casHash string
			switch sourceKind {
			case "local_file":
				if err := os.WriteFile(filepath.Join(lower, "source", "entry"), []byte("content"), 0644); err != nil {
					t.Fatalf("WriteFile(lower/source/entry): %v", err)
				}
			case "cas_file":
				content := []byte("CAS content")
				sum := sha256.Sum256(content)
				casHash = hex.EncodeToString(sum[:])
				mockDir := filepath.Join(root, "mock")
				if err := os.Mkdir(mockDir, 0700); err != nil {
					t.Fatalf("Mkdir(mock): %v", err)
				}
				if err := os.WriteFile(filepath.Join(mockDir, casHash), content, 0644); err != nil {
					t.Fatalf("WriteFile(mock): %v", err)
				}
				store = cas.NewStore(filepath.Join(root, "cas"), mockDir, nil, nil)
			case "symlink":
				if err := os.Symlink("target", filepath.Join(lower, "source", "entry")); err != nil {
					t.Fatalf("Symlink(lower/source/entry): %v", err)
				}
			}

			v := vfs.New(vfs.Config{UpperDir: upper, LocalLower: lower, CAS: store})
			rawFS := fs.NewNodeFS(v.Root(), v.FSOptions(fuse.MountOptions{}))
			source, _ := lookupTestDir(t, v.Root(), "source")
			destination, _ := lookupTestDir(t, v.Root(), "destination")
			if sourceKind == "cas_file" {
				results := v.RegisterFiles(t.Context(), []vfs.FileRegistration{{
					Path: "source/entry", Hash: casHash, Size: int64(len("CAS content")),
				}})
				if results[0].Err != nil {
					t.Fatalf("RegisterFiles: %v", results[0].Err)
				}
			} else {
				_ = lookupTestNode(t, source, "entry")
			}
			if errno := source.Rename(t.Context(), "entry", destination, "moved", 0); errno != 0 {
				t.Fatalf("Rename: %v", errno)
			}

			checkPhysicalDirMode(t, filepath.Join(upper, "source"), sourceMode)
			checkPhysicalDirMode(t, filepath.Join(upper, "destination"), destinationMode)
			fresh := vfs.New(vfs.Config{UpperDir: upper, LocalLower: lower})
			freshRawFS := fs.NewNodeFS(fresh.Root(), fresh.FSOptions(fuse.MountOptions{}))
			_, gotSource := lookupTestDir(t, fresh.Root(), "source")
			_, gotDestination := lookupTestDir(t, fresh.Root(), "destination")
			if gotSource != sourceMode {
				t.Errorf("fresh source mode = %#o, want %#o", gotSource, sourceMode)
			}
			if gotDestination != destinationMode {
				t.Errorf("fresh destination mode = %#o, want %#o", gotDestination, destinationMode)
			}
			_ = rawFS
			_ = freshRawFS
		})
	}
}
