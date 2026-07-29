// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"context"
	"sync"
	"sync/atomic"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/sitc/internal/logf"
)

// PrefetchPoolSize is the number of concurrent blocking Prefetch callers
// needed to fill the batch conveyor (all inflight slots carrying full
// batches). Pools that generate lazy fetch demand should use this size, or
// a high-RTT backend leaves most batch slots empty.
const PrefetchPoolSize = batchMaxInflight * batchMaxBlobs

const (
	// prefetchDirConcurrency bounds how many directory protos are fetched
	// and expanded at once. Directory fetches ride the lazy batcher, so
	// one round trip serves a whole wave of them; the bound must be high
	// enough that discovery outruns the file workers on a high-RTT
	// backend, or the walk drains its own backlog dry.
	prefetchDirConcurrency = 512
	// prefetchFileWorkers is the number of workers pushing file blobs
	// through the lazy fetch class. Prefetch blocks until the blob is on
	// disk, so the pool size is the walk's outstanding fetch demand: with
	// only 512 workers against ~0.9s round trips the walk crawled at
	// ~500 blobs/s with 4 of 64 batch slots in flight.
	prefetchFileWorkers = PrefetchPoolSize
	// prefetchFileQueue bounds the queue feeding the file workers, so the
	// directory walk cannot buffer the whole tree in memory.
	prefetchFileQueue = 2 * prefetchFileWorkers
)

// TreeStats summarizes one PrefetchTree walk.
type TreeStats struct {
	Dirs    int64 // directories expanded
	Files   int64 // file blobs pushed through Prefetch
	Bytes   int64 // total size of those file blobs
	Skipped int64 // file blobs over the prefetch size limit, left on demand
	Errors  int64 // per-node failures (the walk continues past them)
}

// PrefetchTree walks the Directory DAG rooted at root and pushes every file
// and directory blob through the lazy fetch class, so the shared blob cache
// warms in full batches ahead of compiler reads. Per-node errors are logged
// and counted; only ctx cancellation aborts the walk. Blobs over the batch
// threshold stream via ByteStream and bypass the inflight cap; the prefetch
// size limit (SetPrefetchMaxFileSize) skips them so an unbounded stream
// fan-out cannot form.
func (s *Store) PrefetchTree(ctx context.Context, root digest.Digest) (TreeStats, error) {
	w := &treeWalker{
		store:   s,
		dirSem:  make(chan struct{}, prefetchDirConcurrency),
		files:   make(chan digest.Digest, prefetchFileQueue),
		visited: map[string]bool{root.Hash: true},
	}
	var pool sync.WaitGroup
	for range prefetchFileWorkers {
		pool.Go(func() {
			for d := range w.files {
				if ctx.Err() != nil {
					continue
				}
				if err := s.Prefetch(ctx, d.Hash, d.SizeBytes); err != nil && ctx.Err() == nil {
					w.errs.Add(1)
					logf.Warnf("FUSE: PrefetchTree: file %s: %v", d, err)
				}
			}
		})
	}
	w.dirs.Go(func() { w.walkDir(ctx, root) })
	w.dirs.Wait()
	close(w.files)
	pool.Wait()
	return TreeStats{
		Dirs:    w.dirCount.Load(),
		Files:   w.fileCount.Load(),
		Bytes:   w.byteCount.Load(),
		Skipped: w.skipCount.Load(),
		Errors:  w.errs.Load(),
	}, ctx.Err()
}

// treeWalker carries the shared state of one PrefetchTree walk.
type treeWalker struct {
	store  *Store
	dirSem chan struct{}
	files  chan digest.Digest
	dirs   sync.WaitGroup

	mu      sync.Mutex
	visited map[string]bool

	dirCount  atomic.Int64
	fileCount atomic.Int64
	byteCount atomic.Int64
	skipCount atomic.Int64
	errs      atomic.Int64
}

// walkDir expands one directory: it prefetches the Directory proto through
// the lazy batcher, so directory metadata rides the same batches as file
// content, then reads it back from the disk cache, queues its files and
// recurses into unvisited subdirectories.
func (w *treeWalker) walkDir(ctx context.Context, d digest.Digest) {
	if ctx.Err() != nil {
		return
	}
	if d.SizeBytes == 0 {
		// The empty blob is a valid, empty Directory proto.
		w.dirCount.Add(1)
		return
	}
	select {
	case w.dirSem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	// A failed lazy fetch is not counted here: Directory retries the fetch
	// itself and reports the definitive error.
	_ = w.store.Prefetch(ctx, d.Hash, d.SizeBytes)
	dir, err := w.store.Directory(ctx, d)
	<-w.dirSem
	if err != nil {
		w.errs.Add(1)
		logf.Warnf("FUSE: PrefetchTree: directory %s: %v", d, err)
		return
	}
	w.dirCount.Add(1)
	// Symlink targets are inline in the proto; nothing to fetch for them.
	for _, f := range dir.Files {
		fd := digest.FromProto(f.Digest)
		if fd.SizeBytes == 0 {
			continue
		}
		if max := w.store.prefetchMaxFileSize; max > 0 && fd.SizeBytes > max {
			w.skipCount.Add(1)
			continue
		}
		select {
		case w.files <- fd:
			w.fileCount.Add(1)
			w.byteCount.Add(fd.SizeBytes)
		case <-ctx.Done():
			return
		}
	}
	for _, sub := range dir.Directories {
		sd := digest.FromProto(sub.Digest)
		w.mu.Lock()
		seen := w.visited[sd.Hash]
		w.visited[sd.Hash] = true
		w.mu.Unlock()
		if seen {
			continue
		}
		w.dirs.Go(func() { w.walkDir(ctx, sd) })
	}
}
