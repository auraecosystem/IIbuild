// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDirEffectiveMtime(t *testing.T) {
	root := t.TempDir()

	// Create a directory tree with known mtimes.
	dir := filepath.Join(root, "testdir")
	subdir := filepath.Join(dir, "sub")
	err := os.MkdirAll(subdir, 0755)
	if err != nil {
		t.Fatal(err)
	}

	// Create files with specific mtimes.
	baseTime := time.Now().Truncate(time.Second)
	files := map[string]time.Time{
		"a.txt":     baseTime.Add(-2 * time.Second),
		"b.txt":     baseTime.Add(-1 * time.Second),
		"sub/c.txt": baseTime, // newest file
	}
	for name, mtime := range files {
		p := filepath.Join(dir, name)
		err := os.WriteFile(p, []byte("content"), 0644)
		if err != nil {
			t.Fatal(err)
		}
		err = os.Chtimes(p, mtime, mtime)
		if err != nil {
			t.Fatal(err)
		}
	}

	got, err := dirEffectiveMtime(os.DirFS(root), "testdir")
	if err != nil {
		t.Fatalf("dirEffectiveMtime: %v", err)
	}

	// The effective mtime should be at least baseTime (the newest file).
	// Directory and subdirectory mtimes might be newer, so we check >= baseTime.
	if got.Before(baseTime) {
		t.Errorf("dirEffectiveMtime = %v, want >= %v", got, baseTime)
	}
}

func TestDirEffectiveMtime_Empty(t *testing.T) {
	root := t.TempDir()

	dir := filepath.Join(root, "emptydir")
	err := os.MkdirAll(dir, 0755)
	if err != nil {
		t.Fatal(err)
	}

	got, err := dirEffectiveMtime(os.DirFS(root), "emptydir")
	if err != nil {
		t.Fatalf("dirEffectiveMtime: %v", err)
	}

	// Empty dir should return the directory's own mtime.
	if got.IsZero() {
		t.Error("dirEffectiveMtime returned zero time for empty dir")
	}
}

func TestDirEffectiveMtime_NestedUpdate(t *testing.T) {
	root := t.TempDir()

	dir := filepath.Join(root, "testdir")
	subdir := filepath.Join(dir, "a", "b")
	err := os.MkdirAll(subdir, 0755)
	if err != nil {
		t.Fatal(err)
	}

	// Create a deep file with old mtime, and set all directory mtimes old too.
	oldTime := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	deepFile := filepath.Join(subdir, "deep.txt")
	err = os.WriteFile(deepFile, []byte("deep"), 0644)
	if err != nil {
		t.Fatal(err)
	}
	// Set all entries to oldTime.
	for _, p := range []string{deepFile, subdir, filepath.Join(dir, "a"), dir} {
		err = os.Chtimes(p, oldTime, oldTime)
		if err != nil {
			t.Fatal(err)
		}
	}

	mtime1, err := dirEffectiveMtime(os.DirFS(root), "testdir")
	if err != nil {
		t.Fatalf("dirEffectiveMtime: %v", err)
	}

	// Update the deep file with newer mtime.
	newTime := time.Now().Truncate(time.Second)
	err = os.WriteFile(deepFile, []byte("updated"), 0644)
	if err != nil {
		t.Fatal(err)
	}
	err = os.Chtimes(deepFile, newTime, newTime)
	if err != nil {
		t.Fatal(err)
	}

	mtime2, err := dirEffectiveMtime(os.DirFS(root), "testdir")
	if err != nil {
		t.Fatalf("dirEffectiveMtime: %v", err)
	}

	if !mtime2.After(mtime1) {
		t.Errorf("mtime after update (%v) should be after mtime before update (%v)", mtime2, mtime1)
	}
}

func TestDirEffectiveMtime_FileDeletion(t *testing.T) {
	root := t.TempDir()

	dir := filepath.Join(root, "testdir")
	err := os.MkdirAll(dir, 0755)
	if err != nil {
		t.Fatal(err)
	}

	oldTime := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	file := filepath.Join(dir, "a.txt")
	err = os.WriteFile(file, []byte("content"), 0644)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, dir} {
		err = os.Chtimes(p, oldTime, oldTime)
		if err != nil {
			t.Fatal(err)
		}
	}

	mtime1, err := dirEffectiveMtime(os.DirFS(root), "testdir")
	if err != nil {
		t.Fatalf("dirEffectiveMtime: %v", err)
	}

	// Deleting a file updates the parent directory's mtime.
	err = os.Remove(file)
	if err != nil {
		t.Fatal(err)
	}

	mtime2, err := dirEffectiveMtime(os.DirFS(root), "testdir")
	if err != nil {
		t.Fatalf("dirEffectiveMtime: %v", err)
	}

	if !mtime2.After(mtime1) {
		t.Errorf("mtime after deletion (%v) should be after mtime before deletion (%v)", mtime2, mtime1)
	}
}

func TestDirEffectiveMtime_NonExistent(t *testing.T) {
	root := t.TempDir()

	_, err := dirEffectiveMtime(os.DirFS(root), "nonexistent")
	if err == nil {
		t.Fatal("dirEffectiveMtime should return error for non-existent directory")
	}
}
