// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build darwin

package osfs

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"go.chromium.org/build/siso/o11y/iometrics"
)

func TestReadDirAttrs_Empty(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	ofs := &OSFS{IOMetrics: iometrics.New("test")}
	entries, err := ofs.ReadDirAttrs(ctx, dir)
	if err != nil {
		t.Fatalf("ReadDirAttrs(%q): %v", dir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("ReadDirAttrs(%q): got %d entries, want 0: %+v", dir, len(entries), entries)
	}
}

func TestReadDirAttrs_MatchesLstat(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// Regular file.
	reg := filepath.Join(dir, "regular.txt")
	if err := os.WriteFile(reg, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Executable regular file.
	exe := filepath.Join(dir, "script.sh")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Subdirectory (empty).
	sub := filepath.Join(dir, "subdir")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlink (dangling is fine).
	sym := filepath.Join(dir, "link")
	if err := os.Symlink("nowhere", sym); err != nil {
		t.Fatal(err)
	}

	ofs := &OSFS{IOMetrics: iometrics.New("test")}
	got, err := ofs.ReadDirAttrs(ctx, dir)
	if err != nil {
		t.Fatalf("ReadDirAttrs(%q): %v", dir, err)
	}
	sort.Slice(got, func(i, j int) bool { return got[i].Name < got[j].Name })

	want := make(map[string]DirEntryInfo)
	stdEntries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range stdEntries {
		fi, err := os.Lstat(filepath.Join(dir, de.Name()))
		if err != nil {
			t.Fatal(err)
		}
		want[de.Name()] = DirEntryInfo{
			Name:    de.Name(),
			Mode:    fi.Mode(),
			Size:    fi.Size(),
			ModTime: fi.ModTime(),
		}
	}

	if len(got) != len(want) {
		t.Fatalf("ReadDirAttrs returned %d entries, os.ReadDir returned %d\ngot: %+v\nwant: %+v", len(got), len(want), got, want)
	}
	for _, g := range got {
		w, ok := want[g.Name]
		if !ok {
			t.Errorf("unexpected entry %q", g.Name)
			continue
		}
		if g.Mode.Type() != w.Mode.Type() {
			t.Errorf("%s: Mode.Type()=%v, want %v", g.Name, g.Mode.Type(), w.Mode.Type())
		}
		// Permission bits: Lstat on a symlink returns 0777 on Darwin;
		// getattrlistbulk may return the underlying mode. Only compare
		// perms for non-symlink entries.
		if g.Mode&fs.ModeSymlink == 0 {
			if g.Mode.Perm() != w.Mode.Perm() {
				t.Errorf("%s: Mode.Perm()=%v, want %v", g.Name, g.Mode.Perm(), w.Mode.Perm())
			}
		}
		if g.Mode.IsRegular() && g.Size != w.Size {
			t.Errorf("%s: Size=%d, want %d", g.Name, g.Size, w.Size)
		}
		if !g.ModTime.Equal(w.ModTime) {
			t.Errorf("%s: ModTime=%v, want %v", g.Name, g.ModTime, w.ModTime)
		}
	}
}

func TestReadDirAttrs_NotExist(t *testing.T) {
	ctx := context.Background()
	ofs := &OSFS{IOMetrics: iometrics.New("test")}
	_, err := ofs.ReadDirAttrs(ctx, filepath.Join(t.TempDir(), "does-not-exist"))
	if !os.IsNotExist(err) {
		t.Fatalf("ReadDirAttrs on missing dir: got %v, want IsNotExist", err)
	}
}
