// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDirTreeDigest_MtimeBasedRestat documents DigestFromDisk's mtime-based
// restat heuristic for directories: a member's cached per-file digest is reused
// when its size and mtime are unchanged on disk.
//
// A: a content change bumps the member's mtime, so the tree digest changes.
// B (accepted limitation): a same-size, same-mtime rewrite is treated as
// unchanged, the price of not re-reading the whole tree on every restat.
func TestDirTreeDigest_MtimeBasedRestat(t *testing.T) {
	ctx := t.Context()

	t.Run("ContentChangeWithNewMtimeDetected", func(t *testing.T) {
		hfs, root := newDigestHashFS(t)
		dir := filepath.Join(root, "d")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		fileA := filepath.Join(dir, "a")
		if err := os.WriteFile(fileA, []byte("AAAA"), 0644); err != nil {
			t.Fatal(err)
		}
		d1, err := hfs.DigestFromDisk(ctx, root, "d")
		if err != nil {
			t.Fatalf("DigestFromDisk (1st): %v", err)
		}
		// Rewrite with different content; a real rewrite advances mtime.
		if err := os.WriteFile(fileA, []byte("BBBBBBBB"), 0644); err != nil {
			t.Fatal(err)
		}
		newer := time.Now().Add(time.Hour)
		if err := os.Chtimes(fileA, newer, newer); err != nil {
			t.Fatal(err)
		}
		d2, err := hfs.DigestFromDisk(ctx, root, "d")
		if err != nil {
			t.Fatalf("DigestFromDisk (2nd): %v", err)
		}
		if d1 == d2 {
			t.Errorf("tree digest unchanged after a content change with a new mtime: %v", d1)
		}
	})

	t.Run("SameSizeSameMtimeTreatedUnchanged", func(t *testing.T) {
		hfs, root := newDigestHashFS(t)
		dir := filepath.Join(root, "d")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		fileA := filepath.Join(dir, "a")
		if err := os.WriteFile(fileA, []byte("AAAA"), 0644); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(fileA)
		if err != nil {
			t.Fatal(err)
		}
		origMtime := fi.ModTime()
		d1, err := hfs.DigestFromDisk(ctx, root, "d")
		if err != nil {
			t.Fatalf("DigestFromDisk (1st): %v", err)
		}
		// Rewrite with different content of the same size, restoring the
		// exact mtime so size+mtime still match the cached entry.
		if err := os.WriteFile(fileA, []byte("BBBB"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(fileA, origMtime, origMtime); err != nil {
			t.Fatal(err)
		}
		d2, err := hfs.DigestFromDisk(ctx, root, "d")
		if err != nil {
			t.Fatalf("DigestFromDisk (2nd): %v", err)
		}
		if d1 != d2 {
			t.Errorf("tree digest changed on a same-size/same-mtime rewrite: %v -> %v; the mtime-based reuse should treat it as unchanged", d1, d2)
		}
	})
}

// TestDirContentDigest_DetectsSameSizeSameMtime is the content-exact
// counterpart used by restat_content: DirContentDigest reads every member's
// content and so detects a same-size, same-mtime rewrite (the case the
// mtime/size reuse above misses), which matters when archive mtimes are pinned
// (SOURCE_DATE_EPOCH / zip 1980).
func TestDirContentDigest_DetectsSameSizeSameMtime(t *testing.T) {
	ctx := t.Context()
	hfs, root := newDigestHashFS(t)

	dir := filepath.Join(root, "d")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(dir, "a")
	if err := os.WriteFile(fileA, []byte("AAAA"), 0644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(fileA)
	if err != nil {
		t.Fatal(err)
	}
	origMtime := fi.ModTime()

	d1, err := hfs.DirContentDigest(ctx, root, "d")
	if err != nil {
		t.Fatalf("DirContentDigest (1st): %v", err)
	}

	// Rewrite with different content of the same size, restoring the exact
	// mtime so size+mtime still match the cached entry.
	if err := os.WriteFile(fileA, []byte("BBBB"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fileA, origMtime, origMtime); err != nil {
		t.Fatal(err)
	}

	d2, err := hfs.DirContentDigest(ctx, root, "d")
	if err != nil {
		t.Fatalf("DirContentDigest (2nd): %v", err)
	}
	if d1 == d2 {
		t.Errorf("DirContentDigest returned the same digest %v after a same-size/same-mtime content rewrite; content-exact must detect it", d1)
	}
}
