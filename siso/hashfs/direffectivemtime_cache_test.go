// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// TestDirEffectiveMtime_AmortizedAcrossActions proves a directory consumed by
// many up-to-date checks in one build is walked once, not once per check.
func TestDirEffectiveMtime_AmortizedAcrossActions(t *testing.T) {
	ctx := t.Context()
	hfs, root := newDigestHashFS(t)
	mkTreeForDigest(t, root, 30)

	dirEffectiveMtimeWalks.Store(0)
	for range 5 {
		if _, err := hfs.DirEffectiveMtime(ctx, root, "gen"); err != nil {
			t.Fatalf("DirEffectiveMtime: %v", err)
		}
	}
	if w := dirEffectiveMtimeWalks.Load(); w != 1 {
		t.Errorf("walked the tree %d times for 5 checks; want 1 (not amortized)", w)
	}
}

// TestDirEffectiveMtime_StaleValueOnDeepWrite is the core staleness test: after
// warming the cache, a deep descendant gains a newer mtime; the next call must
// return the new max, not the memoized stale value. A value-level assertion (not
// just a walk count) is what catches a cache that hands back a stale timestamp.
func TestDirEffectiveMtime_StaleValueOnDeepWrite(t *testing.T) {
	ctx := t.Context()
	hfs, root := newDigestHashFS(t)
	mkTreeForDigest(t, root, 5)

	first, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime (warm): %v", err)
	}

	// A deep file gains a strictly-newer mtime than anything in the tree.
	future := first.Add(time.Hour)
	if err := hfs.WriteFile(ctx, root, "gen/sub0/newf", []byte("NEW"), false, future, nil, nil); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	second, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime (after write): %v", err)
	}
	if !second.Equal(future) {
		t.Errorf("after deep write got %v; want %v (stale cache returned the old max %v)", second, future, first)
	}
}

// TestDirEffectiveMtime_AncestorInvalidation warms both gen/ and gen/sub0/, then
// writes deep under gen/sub0/. Both the directly-mutated directory and its
// ancestor must report the new mtime, guarding the component-aware prefix match
// (a deep write that fails to bust an enclosing directory is the worst staleness).
func TestDirEffectiveMtime_AncestorInvalidation(t *testing.T) {
	ctx := t.Context()
	hfs, root := newDigestHashFS(t)
	mkTreeForDigest(t, root, 5)

	genBefore, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime(gen): %v", err)
	}
	if _, err := hfs.DirEffectiveMtime(ctx, root, "gen/sub0"); err != nil {
		t.Fatalf("DirEffectiveMtime(gen/sub0): %v", err)
	}

	future := genBefore.Add(time.Hour)
	if err := hfs.WriteFile(ctx, root, "gen/sub0/newf", []byte("NEW"), false, future, nil, nil); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	genAfter, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime(gen) after: %v", err)
	}
	subAfter, err := hfs.DirEffectiveMtime(ctx, root, "gen/sub0")
	if err != nil {
		t.Fatalf("DirEffectiveMtime(gen/sub0) after: %v", err)
	}
	if !subAfter.Equal(future) {
		t.Errorf("gen/sub0 after deep write = %v; want %v (direct dir not invalidated)", subAfter, future)
	}
	if !genAfter.Equal(future) {
		t.Errorf("gen after deep write = %v; want %v (ancestor dir not invalidated)", genAfter, future)
	}
}

// TestDirEffectiveMtime_InvalidatedByAllMutations covers every mutation hook that
// must drop a cached directory effective mtime, asserting the next call re-walks.
func TestDirEffectiveMtime_InvalidatedByAllMutations(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, hfs *HashFS, root, victim string)
	}{
		{"WriteFile", func(t *testing.T, hfs *HashFS, root, victim string) {
			if err := hfs.WriteFile(ctx, root, "gen/sub0/extra", []byte("x"), false, time.Now(), nil, nil); err != nil {
				t.Fatal(err)
			}
		}},
		{"Update", func(t *testing.T, hfs *HashFS, root, victim string) {
			data := digest.FromBytes("newf", []byte("NEW"))
			if err := hfs.Update(ctx, root, []UpdateEntry{{
				Name:    "gen/sub0/newf",
				Entry:   &merkletree.Entry{Data: data},
				Mode:    0644,
				ModTime: time.Now(),
			}}); err != nil {
				t.Fatal(err)
			}
		}},
		{"Remove", func(t *testing.T, hfs *HashFS, root, victim string) {
			if err := hfs.Remove(ctx, root, victim); err != nil {
				t.Fatal(err)
			}
		}},
		{"RemoveAll", func(t *testing.T, hfs *HashFS, root, victim string) {
			if err := hfs.RemoveAll(ctx, root, victim); err != nil {
				t.Fatal(err)
			}
		}},
		{"Forget", func(t *testing.T, hfs *HashFS, root, victim string) {
			hfs.Forget(ctx, root, []string{victim})
		}},
		{"ForgetMissingsInDir", func(t *testing.T, hfs *HashFS, root, victim string) {
			hfs.ForgetMissingsInDir(ctx, root, "gen")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hfs, root := newDigestHashFS(t)
			mkTreeForDigest(t, root, 8)
			const victim = "gen/sub0/f0.dat"

			if _, err := hfs.DirEffectiveMtime(ctx, root, "gen"); err != nil {
				t.Fatalf("warm: %v", err)
			}
			// Warm, then count only post-warm walks.
			dirEffectiveMtimeWalks.Store(0)
			if _, err := hfs.DirEffectiveMtime(ctx, root, "gen"); err != nil {
				t.Fatalf("cache-hit read: %v", err)
			}
			if w := dirEffectiveMtimeWalks.Load(); w != 0 {
				t.Fatalf("%s: cache not warm, pre-mutation read re-walked (walks=%d)", tc.name, w)
			}

			tc.mutate(t, hfs, root, victim)

			if _, err := hfs.DirEffectiveMtime(ctx, root, "gen"); err != nil {
				t.Fatalf("post-mutation read: %v", err)
			}
			if w := dirEffectiveMtimeWalks.Load(); w != 1 {
				t.Errorf("%s did not invalidate the cached effective mtime: post-mutation walks=%d; want 1", tc.name, w)
			}
		})
	}
}

// TestDirEffectiveMtime_InvalidatedByRefresh verifies Refresh drops the memoized
// effective mtime, since Refresh re-syncs hashfs with on-disk truth. A new file
// appearing on disk before the Refresh must raise the effective mtime afterwards,
// not be masked by a stale cache entry that survived the Refresh.
func TestDirEffectiveMtime_InvalidatedByRefresh(t *testing.T) {
	ctx := t.Context()
	hfs, root := newDigestHashFS(t)
	if err := os.MkdirAll(filepath.Join(root, "gen", "sub0"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "gen", "sub0", "a"), []byte("A"), 0644); err != nil {
		t.Fatal(err)
	}

	first, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime (warm): %v", err)
	}

	// A new, strictly-newer file appears on disk, then Refresh re-syncs the tree.
	nf := filepath.Join(root, "gen", "sub0", "b")
	if err := os.WriteFile(nf, []byte("B"), 0644); err != nil {
		t.Fatal(err)
	}
	newTime := first.Add(time.Hour)
	if err := os.Chtimes(nf, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if err := hfs.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	second, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime (after refresh): %v", err)
	}
	if !second.After(first) {
		t.Errorf("after Refresh got %v; want newer than %v (stale cache survived Refresh)", second, first)
	}
}

// TestDirEffectiveMtime_ConcurrentReadDuringMutation documents the cache's
// concurrency contract: under -race, concurrent reads alongside a mutation must
// not data-race, and once the mutation completes the effective mtime reflects it.
func TestDirEffectiveMtime_ConcurrentReadDuringMutation(t *testing.T) {
	ctx := t.Context()
	hfs, root := newDigestHashFS(t)
	mkTreeForDigest(t, root, 20)

	warm, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime (warm): %v", err)
	}
	writeTime := warm.Add(time.Hour)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := hfs.DirEffectiveMtime(ctx, root, "gen"); err != nil {
				t.Errorf("concurrent read: %v", err)
			}
		})
	}
	wg.Go(func() {
		if err := hfs.WriteFile(ctx, root, "gen/sub0/concurrent", []byte("x"), false, writeTime, nil, nil); err != nil {
			t.Errorf("concurrent write: %v", err)
		}
	})
	wg.Wait()

	got, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime (after): %v", err)
	}
	if got.Before(writeTime) {
		t.Errorf("after concurrent write got %v; want >= %v (stale after mutation settled)", got, writeTime)
	}
}

// BenchmarkDirEffectiveMtime measures the warm-cache per-call cost (the
// per-check fan-out cost), reporting walks/op to prove the cache is hit.
func BenchmarkDirEffectiveMtime(b *testing.B) {
	ctx := b.Context()
	hfs, root := newDigestHashFS(b)
	mkTreeForDigest(b, root, 1000)
	if _, err := hfs.DirEffectiveMtime(ctx, root, "gen"); err != nil {
		b.Fatalf("warm: %v", err)
	}

	dirEffectiveMtimeWalks.Store(0)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := hfs.DirEffectiveMtime(ctx, root, "gen"); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(dirEffectiveMtimeWalks.Load())/float64(b.N), "walks/op")
}

// TestDirEffectiveMtime_StoreAfterInvalidate proves the store-after-invalidate
// race is closed: if an overlapping mutation invalidates the cache AFTER a
// read's subtree walk but BEFORE it stores the result, the stored (now-stale)
// value must not be served. dirMtimeAfterWalkHook injects exactly that
// interleaving deterministically. Without the generation stamp the reader stores
// the pre-mutation max and serves it forever (an under-build); with it, the next
// read sees the bumped generation, rejects the snapshot, and re-walks.
func TestDirEffectiveMtime_StoreAfterInvalidate(t *testing.T) {
	ctx := t.Context()
	hfs, root := newDigestHashFS(t)
	mkTreeForDigest(t, root, 5)

	// Strictly newer than every os-created tree file (mtimes ~now).
	future := time.Now().Add(time.Hour)
	var once sync.Once
	dirMtimeAfterWalkHook = func(string) {
		once.Do(func() {
			// Written after the walk read the tree but before the snapshot is
			// stored. WriteFile invalidates the cache (bumps the box gen).
			if err := hfs.WriteFile(ctx, root, "gen/sub0/raced", []byte("NEW"), false, future, nil, nil); err != nil {
				t.Errorf("WriteFile in hook: %v", err)
			}
		})
	}
	t.Cleanup(func() { dirMtimeAfterWalkHook = nil })

	// Cold read: its walk misses the not-yet-written raced file; the hook then
	// writes it + invalidates; the read then stores the stale (pre-write) max.
	if _, err := hfs.DirEffectiveMtime(ctx, root, "gen"); err != nil {
		t.Fatalf("DirEffectiveMtime (raced): %v", err)
	}
	dirMtimeAfterWalkHook = nil // the verification read must not re-trigger

	got, err := hfs.DirEffectiveMtime(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DirEffectiveMtime (verify): %v", err)
	}
	if !got.Equal(future) {
		t.Errorf("after a mutation raced the walk got %v; want %v (a stale snapshot was served; the store-after-invalidate window is open)", got, future)
	}
}
