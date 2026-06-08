// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// mkTreeForDigest materializes a directory tree on disk under root/gen with
// nFiles regular files spread across a few subdirectories, returning the file
// count. It is the synthetic generated-output tree used to exercise
// dirTreeDigest's per-call cost and its redundant-read behavior.
func mkTreeForDigest(t testing.TB, root string, nFiles int) int {
	t.Helper()
	const dir = "gen"
	const subdirs = 8
	for i := range nFiles {
		rel := filepath.Join(dir, fmt.Sprintf("sub%d", i%subdirs), fmt.Sprintf("f%d.dat", i))
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		// Distinct content per file so digests differ.
		if err := os.WriteFile(full, fmt.Appendf(nil, "content-%d-payload", i), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return nFiles
}

func newDigestHashFS(t testing.TB) (*HashFS, string) {
	t.Helper()
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hfs, err := New(ctx, Option{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hfs.Close(ctx) })
	if err := hfs.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	return hfs, root
}

// TestDirTreeDigest_RereadsCachedTree verifies the reuse fast path: a second
// dirTreeDigest of an unchanged tree reuses each file's cached digest and reads
// 0 files from disk, even though the first call is what populated those cached
// digests. Without the reuse the whole tree would be re-hashed on every restat.
func TestDirTreeDigest_RereadsCachedTree(t *testing.T) {
	ctx := t.Context()
	hfs, root := newDigestHashFS(t)
	n := mkTreeForDigest(t, root, 50)

	// First call: reads and caches every file's digest in hashfs.
	if _, err := hfs.dirTreeDigest(ctx, root, "gen", true); err != nil {
		t.Fatalf("dirTreeDigest (1st): %v", err)
	}

	// Second call on the unchanged tree: should reuse the cached digests.
	digestFromDiskContentReads.Store(0)
	if _, err := hfs.dirTreeDigest(ctx, root, "gen", true); err != nil {
		t.Fatalf("dirTreeDigest (2nd): %v", err)
	}
	reads := digestFromDiskContentReads.Load()
	t.Logf("2nd dirTreeDigest on an unchanged %d-file tree read %d files from disk", n, reads)
	if reads != 0 {
		t.Errorf("dirTreeDigest re-read %d/%d files whose digests are already cached; want 0 (redundant whole-tree read on every restat)", reads, n)
	}
}

// BenchmarkDirTreeDigest measures the per-call cost of dirTreeDigest on a warm
// (already-cached) tree, the restat hot path. It reports files-read-from-disk
// per op alongside ns/op and allocs so a fix's effect on redundant I/O is
// visible directly.
func BenchmarkDirTreeDigest(b *testing.B) {
	ctx := b.Context()
	hfs, root := newDigestHashFS(b)
	n := mkTreeForDigest(b, root, 1000)

	// Warm the cache so the benchmark measures the steady-state restat cost.
	if _, err := hfs.dirTreeDigest(ctx, root, "gen", true); err != nil {
		b.Fatalf("dirTreeDigest (warm): %v", err)
	}

	digestFromDiskContentReads.Store(0)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := hfs.dirTreeDigest(ctx, root, "gen", true); err != nil {
			b.Fatalf("dirTreeDigest: %v", err)
		}
	}
	b.ReportMetric(float64(digestFromDiskContentReads.Load())/float64(b.N), "fileReads/op")
	b.ReportMetric(float64(n), "files")
}
