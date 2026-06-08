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

// TestDirTreeDigest_MtimeBasedRestat documents the deliberate restat
// heuristic in DigestFromDisk for directories: dirTreeDigest reuses each
// member's hashfs-cached per-file digest when the member's size and mtime are
// unchanged on disk (digestForTree's reuse guard). mtime is the change
// signal, matching how siso/ninja/make detect changes, and how a local flat
// file output under restat_content is handled (force-changed when its mtime
// is unchanged, never trusting a same-mtime rewrite).
//
// Consequence A (the common case): a content change bumps the member's mtime,
// so the tree digest changes and downstream consumers retrigger.
//
// Consequence B (the accepted limitation): a member rewritten with both the
// same size and the same mtime is treated as unchanged. Forcing detection
// here would re-read the whole tree's content on every restat, which the
// reuse exists to avoid on the large generated trees this feature targets.
func TestDirTreeDigest_MtimeBasedRestat(t *testing.T) {
	ctx := t.Context()

	// Consequence A: a content change with a fresh mtime is detected.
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

	// Consequence B: a same-size, same-mtime rewrite is intentionally treated
	// as unchanged (mtime-based restat; see DigestFromDisk's doc).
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
// counterpart: restat_content uses DirContentDigest, which reads every
// member's content and therefore detects a rewrite that preserves both size
// and mtime (the case DigestFromDisk's mtime/size reuse misses above). This is
// the path that makes restat_content's "did the content change?" guarantee
// hold even when archive mtimes are pinned (SOURCE_DATE_EPOCH / zip 1980).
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
