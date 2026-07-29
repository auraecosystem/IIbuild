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
	"time"

	"go.chromium.org/build/sitc/vfs"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestRegisterFilesRejectsTraversal verifies that registration paths that
// escape the workspace root (or are empty) fail with a per-file error and
// do not create any node.
func TestRegisterFilesRejectsTraversal(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{})
	ctx := t.Context()

	// A sibling of the upper directory acts as the traversal victim: a
	// path of ../../victim from inside the tree must never reach it.
	victim := filepath.Join(filepath.Dir(m.UpperDir), "victim")
	if err := os.WriteFile(victim, []byte("precious"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	badPaths := []string{
		"../evil",
		"../../victim",
		"a/../../evil",
		"..",
		"",
		".",
		"/",
	}
	for _, p := range badPaths {
		res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{
			Path: p,
			Hash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			Size: 0,
		}})
		if res[0].Err == nil {
			t.Errorf("RegisterFiles(%q): got nil error, want rejection", p)
		}
		if res[0].Injected {
			t.Errorf("RegisterFiles(%q): got Injected=true, want false", p)
		}
	}

	// A normal relative path (with or without a leading slash) still works.
	for _, p := range []string{"ok/file1", "/ok/file2"} {
		res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{
			Path: p,
			Hash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			Size: 0,
		}})
		if res[0].Err != nil {
			t.Errorf("RegisterFiles(%q): unexpected error: %v", p, res[0].Err)
		}
		if !res[0].Injected {
			t.Errorf("RegisterFiles(%q): got Injected=false, want true", p)
		}
	}
}

// TestRegisterFilesUpdatesExistingNode verifies that re-registering an
// already registered path with a new digest updates the node instead of
// silently keeping the old content, and that identical re-registrations
// stay no-ops.
func TestRegisterFilesUpdatesExistingNode(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true})
	ctx := t.Context()

	c1 := []byte("first content")
	c2 := []byte("second content, longer")
	h1 := seedBlob(t, m.MockDir, c1)
	h2 := seedBlob(t, m.MockDir, c2)

	reg := vfs.FileRegistration{Path: "out/a.o", Hash: h1, Size: int64(len(c1))}
	if res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{reg}); res[0].Err != nil || !res[0].Injected {
		t.Fatalf("initial registration: err=%v injected=%t", res[0].Err, res[0].Injected)
	}
	mountPath := filepath.Join(m.MountDir, "out/a.o")
	if got, err := os.ReadFile(mountPath); err != nil || string(got) != string(c1) {
		t.Fatalf("first read: got %q, %v; want %q", got, err, c1)
	}

	// Same digest again: a no-op, not an error.
	if res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{reg}); res[0].Err != nil || res[0].Injected {
		t.Errorf("idempotent re-registration: err=%v injected=%t; want nil, false", res[0].Err, res[0].Injected)
	}

	// New digest for the same path (an incremental rebuild): the node must
	// serve the new content, size and mode.
	reg2 := vfs.FileRegistration{Path: "out/a.o", Hash: h2, Size: int64(len(c2)), IsExecutable: true}
	res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{reg2})
	if res[0].Err != nil {
		t.Fatalf("re-registration: %v", res[0].Err)
	}
	if !res[0].Injected {
		t.Errorf("re-registration with new digest: got Injected=false, want true")
	}
	if got, err := os.ReadFile(mountPath); err != nil || string(got) != string(c2) {
		t.Errorf("read after update: got %q, %v; want %q", got, err, c2)
	}
	st, err := os.Stat(mountPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if got, want := st.Size(), int64(len(c2)); got != want {
		t.Errorf("size after update = %d, want %d", got, want)
	}
	if st.Mode()&0111 == 0 {
		t.Errorf("mode after update = %v, want executable", st.Mode())
	}
}

// TestRegisterFilesRejectsNonFileConflict verifies that re-registering a
// path that exists as a directory fails instead of silently succeeding.
func TestRegisterFilesRejectsNonFileConflict(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{})
	ctx := t.Context()

	if err := os.Mkdir(filepath.Join(m.MountDir, "dir1"), 0755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{
		Path: "dir1",
		Hash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Size: 0,
	}})
	if res[0].Err == nil {
		t.Errorf("registering over a directory: got nil error, want conflict")
	}
}

func seedBlob(t *testing.T, mockDir string, content []byte) string {
	t.Helper()
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(mockDir, hash), content, 0644); err != nil {
		t.Fatalf("seedBlob: %v", err)
	}
	return hash
}

// TestRegisterInvalidatesNewParents primes a negative dentry for a parent
// directory and then registers a file beneath it. The registration must
// invalidate the cached ENOENT for every newly created path component, or
// the output stays unreachable until the negative timeout expires.
func TestRegisterInvalidatesNewParents(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true})
	ctx := t.Context()

	// Prime negative dentries (the default config caches them for an
	// hour, like production).
	if _, err := os.Lstat(filepath.Join(m.MountDir, "gen")); !os.IsNotExist(err) {
		t.Fatalf("Lstat(gen) before registration: %v, want ENOENT", err)
	}
	if _, err := os.Lstat(filepath.Join(m.MountDir, "gen", "sub")); !os.IsNotExist(err) {
		t.Fatalf("Lstat(gen/sub) before registration: %v, want ENOENT", err)
	}

	content := []byte("late output")
	res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{
		Path: "gen/sub/late.txt",
		Hash: seedBlob(t, m.MockDir, content),
		Size: int64(len(content)),
	}})
	if res[0].Err != nil || !res[0].Injected {
		t.Fatalf("RegisterFiles: err=%v injected=%t", res[0].Err, res[0].Injected)
	}

	if got, err := os.ReadFile(filepath.Join(m.MountDir, "gen", "sub", "late.txt")); err != nil || string(got) != string(content) {
		t.Errorf("registered output: got %q, %v; want %q", got, err, content)
	}
}

// TestReRegistrationPreservesMtime verifies that re-registering a path
// with a new digest does not bump the node's mtime: siso sets output
// mtimes explicitly (chtimes after registration) and records them in its
// state file. A self-bumped mtime invalidates that state and turns the
// next null build into a mass rebuild.
func TestReRegistrationPreservesMtime(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true, Cache: &vfs.CacheConfig{}})
	ctx := t.Context()

	c1 := []byte("first output")
	c2 := []byte("second output!")
	h1 := seedBlob(t, m.MockDir, c1)
	h2 := seedBlob(t, m.MockDir, c2)

	if res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{Path: "out/x.d", Hash: h1, Size: int64(len(c1))}}); res[0].Err != nil {
		t.Fatalf("register: %v", res[0].Err)
	}

	// Siso pins the output mtime after registration.
	mountPath := filepath.Join(m.MountDir, "out/x.d")
	want := time.Date(2026, 7, 1, 12, 0, 0, 0, time.Local)
	if err := os.Chtimes(mountPath, want, want); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// An incremental re-registration with new content must keep it.
	if res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{Path: "out/x.d", Hash: h2, Size: int64(len(c2))}}); res[0].Err != nil || !res[0].Injected {
		t.Fatalf("re-register: err=%v injected=%t", res[0].Err, res[0].Injected)
	}
	fi, err := os.Stat(mountPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !fi.ModTime().Equal(want) {
		t.Errorf("mtime after re-registration = %v, want %v", fi.ModTime(), want)
	}
	if got, err := os.ReadFile(mountPath); err != nil || string(got) != string(c2) {
		t.Errorf("content after re-registration: got %q, %v; want %q", got, err, c2)
	}
}
