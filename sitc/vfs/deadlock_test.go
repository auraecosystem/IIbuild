// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"go.chromium.org/build/sitc/vfs"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestRegisterFilesConcurrentWithFUSEOps hammers RegisterFiles concurrently
// with FUSE operations (lookup, mkdir, create, readdir) on the same set of
// directories. RegisterFiles takes treeMu and then calls go-fuse
// (NewPersistentInode/AddChild), while the FUSE handlers are entered by
// go-fuse holding its own inode locks and then take treeMu. If those two
// lock orders conflict the daemon deadlocks, which is the hang observed in
// the chrome benchmark where ~1600 RegisterFiles calls stalled.
//
// A watchdog dumps all goroutine stacks and fails if the workers stop making
// progress, so a deadlock produces both sides of the lock cycle.
func TestRegisterFilesConcurrentWithFUSEOps(t *testing.T) {
	const (
		numDirs     = 16
		filesPerDir = 64
		workers     = 48
		testBudget  = 10 * time.Second
		stuckBudget = 60 * time.Second
	)

	// A remote CAS tree so FUSE lookups exercise lookupRemote (which takes
	// treeMu), overlapping the directories RegisterFiles injects into.
	tmp := t.TempDir()
	mockDir := filepath.Join(tmp, "mock-tree")
	if err := os.MkdirAll(mockDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	rootDigest, remotePaths := buildBenchTree(t, mockDir, numDirs, filesPerDir)
	m := vfstest.Mount(t, vfstest.Options{
		MockCAS:    true,
		RootDigest: rootDigest,
	})
	linkMockDir(t, mockDir, m.MockDir)
	blobs := seedMockBlobs(t, m.MockDir, benchBlobSize)

	var ops atomic.Int64
	done := make(chan struct{})
	deadline := time.Now().Add(testBudget)
	var wg sync.WaitGroup

	// RegisterFiles workers: inject fresh files into the shared dirs.
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ctx := t.Context()
			var seq int
			for time.Now().Before(deadline) {
				seq++
				dir := fmt.Sprintf("d%03d", (w+seq)%numDirs)
				regs := make([]vfs.FileRegistration, 8)
				for i := range regs {
					b := blobs[i%len(blobs)]
					regs[i] = vfs.FileRegistration{
						Path: fmt.Sprintf("%s/w%d_%d_%d.o", dir, w, seq, i),
						Hash: b.hash,
						Size: b.size,
					}
				}
				for _, res := range m.VFS.RegisterFiles(ctx, regs) {
					if res.Err != nil {
						t.Errorf("RegisterFiles: %v", res.Err)
						return
					}
				}
				ops.Add(1)
			}
		}(w)
	}

	// FUSE-op workers: lookup/mkdir/create/readdir through the mount on the
	// same dirs, so go-fuse holds inode locks while RegisterFiles wants them.
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			var st unix.Stat_t
			var seq int
			for time.Now().Before(deadline) {
				seq++
				// Look up remote children (lookupRemote -> treeMu) in the
				// same dirs RegisterFiles injects into.
				rp := remotePaths[(w*7+seq)%len(remotePaths)]
				_ = unix.Lstat(filepath.Join(m.MountDir, rp), &st)
				dir := filepath.Join(m.MountDir, fmt.Sprintf("d%03d", (w+seq)%numDirs))
				if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
					_ = unix.Lstat(filepath.Join(dir, entries[len(entries)-1].Name()), &st)
				}
				if f, err := os.Create(filepath.Join(dir, fmt.Sprintf("local_%d_%d", w, seq))); err == nil {
					f.Close()
				}
				ops.Add(1)
			}
		}(w)
	}

	go func() {
		wg.Wait()
		close(done)
	}()

	// Watchdog: if progress stops for stuckBudget, dump stacks and fail.
	select {
	case <-done:
		t.Logf("completed %d operations without deadlock", ops.Load())
	case <-time.After(testBudget + stuckBudget):
		buf := make([]byte, 1<<20)
		if p := pprof.Lookup("goroutine"); p != nil {
			_ = p.WriteTo(os.Stderr, 2)
		}
		_ = buf
		t.Fatalf("deadlock: workers stuck after %v (completed %d ops); see goroutine dump above", testBudget+stuckBudget, ops.Load())
	}
}
