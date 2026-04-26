// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

func newCASForMerkle(t *testing.T) *blobstore.ContentAddressableStorage {
	t.Helper()
	cas, err := blobstore.New(context.Background(), t.TempDir(), false)
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	return cas
}

// putFile stores payload in the CAS and returns the digest.
func putFile(t *testing.T, cas *blobstore.ContentAddressableStorage, payload []byte) digest.Digest {
	t.Helper()
	d, err := cas.Put(payload)
	if err != nil {
		t.Fatalf("cas.Put: %v", err)
	}
	return d
}

// TestMaterializeFile_ContentLinked verifies the basic invariant: the
// materialized file reads back the bytes that were uploaded to the CAS, and
// the on-disk mode matches the model's requested 0644 (rather than the CAS
// blob's 0600 from os.CreateTemp).
func TestMaterializeFile_ContentLinked(t *testing.T) {
	cas := newCASForMerkle(t)
	want := []byte("default mode payload")
	d := putFile(t, cas, want)

	dst := filepath.Join(t.TempDir(), "out")
	if err := MaterializeFile(cas, dst, model.KajiyaFile{Digest: d, UnixMode: 0o644}); err != nil {
		t.Fatalf("MaterializeFile: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("content = %q, want %q", got, want)
	}
	fi, err := os.Lstat(dst)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o644 {
		t.Errorf("mode = %v, want 0644", got)
	}
}

// TestMaterializeFile_DefaultModeIsSet pins the fix for the silent
// "skip chmod when mode == 0644" optimisation: a model that requests the
// REAPI default mode (0644 for non-executables) must still see the right
// permission bits on disk, because the CAS blob source is 0600.
func TestMaterializeFile_DefaultModeIsSet(t *testing.T) {
	cas := newCASForMerkle(t)
	d := putFile(t, cas, []byte("default mode"))

	// Sanity-check the precondition the bug depended on: the CAS blob is 0600.
	if fi, err := os.Lstat(cas.Path(d)); err != nil {
		t.Fatalf("Lstat CAS blob: %v", err)
	} else if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("CAS blob mode = %v, want 0600 (test precondition)", got)
	}

	dst := filepath.Join(t.TempDir(), "out")
	if err := MaterializeFile(cas, dst, model.KajiyaFile{Digest: d, UnixMode: 0o644}); err != nil {
		t.Fatalf("MaterializeFile: %v", err)
	}
	fi, err := os.Lstat(dst)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o644 {
		t.Errorf("mode = %v, want 0644", got)
	}
}

func TestMaterializeFile_ExecutableMode(t *testing.T) {
	cas := newCASForMerkle(t)
	d := putFile(t, cas, []byte("#!/bin/sh\nexit 0\n"))

	dst := filepath.Join(t.TempDir(), "script.sh")
	if err := MaterializeFile(cas, dst, model.KajiyaFile{Digest: d, UnixMode: 0o755}); err != nil {
		t.Fatalf("MaterializeFile: %v", err)
	}
	fi, err := os.Lstat(dst)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o755 {
		t.Errorf("mode = %v, want 0755", got)
	}
}

func TestMaterializeFile_Mtime(t *testing.T) {
	cas := newCASForMerkle(t)
	d := putFile(t, cas, []byte("with mtime"))

	want := time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC)
	dst := filepath.Join(t.TempDir(), "out")
	if err := MaterializeFile(cas, dst, model.KajiyaFile{Digest: d, UnixMode: 0o644, Mtime: want}); err != nil {
		t.Fatalf("MaterializeFile: %v", err)
	}
	fi, err := os.Lstat(dst)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.ModTime().UTC(); !got.Equal(want) {
		t.Errorf("mtime = %v, want %v", got, want)
	}
}

// TestMaterializeFile_MissingBlob asserts the error path: when the requested
// digest isn't in the CAS, the wrapped error must carry the underlying
// MissingBlobsError so callers can map to gRPC NOT_FOUND.
func TestMaterializeFile_MissingBlob(t *testing.T) {
	cas := newCASForMerkle(t)
	missing := digest.FromBlob([]byte("never uploaded"))

	dst := filepath.Join(t.TempDir(), "out")
	err := MaterializeFile(cas, dst, model.KajiyaFile{Digest: missing, UnixMode: 0o644})
	if err == nil {
		t.Fatal("MaterializeFile on missing blob succeeded; want error")
	}
	var mbe *blobstore.MissingBlobsError
	if !errors.As(err, &mbe) {
		t.Fatalf("error = %v (%T), want a wrapped *MissingBlobsError", err, err)
	}
}

// TestMaterializeDirectory_FilesAndSubdirs verifies the happy path: every
// declared file is linked from the CAS and every declared subdir name shows
// up as an empty directory. Recursive materialization is the
// TreeRepository's job, not MaterializeDirectory's.
func TestMaterializeDirectory_FilesAndSubdirs(t *testing.T) {
	cas := newCASForMerkle(t)
	helloD := putFile(t, cas, []byte("hello"))
	worldD := putFile(t, cas, []byte("world"))

	root := t.TempDir()
	dir := &model.KajiyaDirectory{
		Files: []model.KajiyaFile{
			{Name: "hello.txt", Digest: helloD, UnixMode: 0o644},
			{Name: "world.txt", Digest: worldD, UnixMode: 0o644},
		},
		Dirs:     []string{"empty", "also-empty"},
		UnixMode: 0o755,
	}
	if err := MaterializeDirectory(cas, root, dir, false); err != nil {
		t.Fatalf("MaterializeDirectory: %v", err)
	}

	helloBytes, err := os.ReadFile(filepath.Join(root, "hello.txt"))
	if err != nil || string(helloBytes) != "hello" {
		t.Errorf("hello.txt = %q, err=%v; want \"hello\"", helloBytes, err)
	}
	worldBytes, err := os.ReadFile(filepath.Join(root, "world.txt"))
	if err != nil || string(worldBytes) != "world" {
		t.Errorf("world.txt = %q, err=%v; want \"world\"", worldBytes, err)
	}
	for _, name := range []string{"empty", "also-empty"} {
		fi, err := os.Stat(filepath.Join(root, name))
		if err != nil {
			t.Errorf("Stat %s: %v", name, err)
			continue
		}
		if !fi.IsDir() {
			t.Errorf("%s is not a directory", name)
		}
	}
}

func TestMaterializeDirectory_Symlinks(t *testing.T) {
	cas := newCASForMerkle(t)
	root := t.TempDir()
	dir := &model.KajiyaDirectory{
		Symlinks: []model.KajiyaSymlink{
			{Name: "link-to-bin", Target: "/usr/bin"},
			{Name: "rel-link", Target: "./payload.txt"},
		},
		UnixMode: 0o755,
	}
	if err := MaterializeDirectory(cas, root, dir, false); err != nil {
		t.Fatalf("MaterializeDirectory: %v", err)
	}

	for _, sl := range dir.Symlinks {
		got, err := os.Readlink(filepath.Join(root, sl.Name))
		if err != nil {
			t.Errorf("Readlink %s: %v", sl.Name, err)
			continue
		}
		if got != sl.Target {
			t.Errorf("Readlink %s = %q, want %q", sl.Name, got, sl.Target)
		}
	}
}

// TestMaterializeDirectory_DefaultDirModeIsSet pins the fix for the silent
// "skip chmod when mode == 0755" optimisation. The TreeRepository creates
// the materialization scratch directory via os.MkdirTemp (0700), so a model
// that requests the REAPI default 0755 must still chmod down to disk.
func TestMaterializeDirectory_DefaultDirModeIsSet(t *testing.T) {
	cas := newCASForMerkle(t)
	root, err := os.MkdirTemp(t.TempDir(), "scratch-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	if fi, err := os.Lstat(root); err != nil {
		t.Fatalf("Lstat: %v", err)
	} else if got := fi.Mode().Perm(); got != 0o700 {
		t.Fatalf("MkdirTemp root mode = %v, want 0700 (test precondition)", got)
	}

	dir := &model.KajiyaDirectory{UnixMode: 0o755}
	if err := MaterializeDirectory(cas, root, dir, false); err != nil {
		t.Fatalf("MaterializeDirectory: %v", err)
	}
	fi, err := os.Lstat(root)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o755 {
		t.Errorf("dir mode = %v, want 0755", got)
	}
}

func TestMaterializeDirectory_DirModeAndMtime(t *testing.T) {
	cas := newCASForMerkle(t)
	root := t.TempDir()
	wantMtime := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	dir := &model.KajiyaDirectory{
		UnixMode: 0o750,
		Mtime:    wantMtime,
	}
	if err := MaterializeDirectory(cas, root, dir, false); err != nil {
		t.Fatalf("MaterializeDirectory: %v", err)
	}
	fi, err := os.Lstat(root)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o750 {
		t.Errorf("dir mode = %v, want 0750", got)
	}
	if got := fi.ModTime().UTC(); !got.Equal(wantMtime) {
		t.Errorf("dir mtime = %v, want %v", got, wantMtime)
	}
}

// TestMaterializeDirectory_WithOutputs covers the withOutputs=true branch:
// output parent directories are stubbed out, but output files themselves
// must NOT exist.
func TestMaterializeDirectory_WithOutputs(t *testing.T) {
	cas := newCASForMerkle(t)
	root := t.TempDir()
	dir := &model.KajiyaDirectory{
		Outputs: []model.KajiyaOutput{
			{Name: "out/result.txt", Type: model.File},
		},
		UnixMode: 0o755,
	}
	if err := MaterializeDirectory(cas, root, dir, true); err != nil {
		t.Fatalf("MaterializeDirectory: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(root, "out")); err != nil || !fi.IsDir() {
		t.Errorf("out is not a directory: fi=%v err=%v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(root, "out", "result.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("output file should not exist before action runs: err=%v", err)
	}
}

func TestCreateOutputDirectories_NestedOutputs(t *testing.T) {
	root := t.TempDir()
	dir := &model.KajiyaDirectory{
		Outputs: []model.KajiyaOutput{
			{Name: "a/b/c.out", Type: model.File},
			{Name: "a/d/e.out", Type: model.File},
			{Name: "top-level.out", Type: model.File}, // parent is ".", short-circuits
		},
	}
	if err := CreateOutputDirectories(root, dir); err != nil {
		t.Fatalf("CreateOutputDirectories: %v", err)
	}

	wantDirs := []string{"a", "a/b", "a/d"}
	for _, d := range wantDirs {
		fi, err := os.Stat(filepath.Join(root, d))
		if err != nil || !fi.IsDir() {
			t.Errorf("%s is not a directory: fi=%v err=%v", d, fi, err)
		}
	}
	// The output files must NOT exist yet — only their parent directories.
	for _, f := range []string{"a/b/c.out", "a/d/e.out", "top-level.out"} {
		if _, err := os.Stat(filepath.Join(root, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("output %s should not exist: err=%v", f, err)
		}
	}
}

// TestCreateOutputDirectories_DedupesParents asserts that multiple outputs
// sharing a parent directory don't trigger a second Mkdir on that parent
// (which would fail with EEXIST and bubble up as an error).
func TestCreateOutputDirectories_DedupesParents(t *testing.T) {
	root := t.TempDir()
	dir := &model.KajiyaDirectory{
		Outputs: []model.KajiyaOutput{
			{Name: "shared/a.out", Type: model.File},
			{Name: "shared/b.out", Type: model.File},
			{Name: "shared/c.out", Type: model.File},
		},
	}
	if err := CreateOutputDirectories(root, dir); err != nil {
		t.Fatalf("CreateOutputDirectories: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"shared"}) {
		t.Errorf("root entries = %v, want [shared]", names)
	}
}
