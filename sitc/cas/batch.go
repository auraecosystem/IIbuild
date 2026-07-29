// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"context"
	"sync"
	"time"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/sitc/internal/logf"
)

const (
	// batchByteThreshold routes a blob through the batcher; larger blobs
	// stream via ByteStream as before.
	batchByteThreshold = 1 << 20
	// batchMaxBytes caps one batch so the BatchReadBlobs response stays
	// under the 4MB gRPC message limit with room for proto overhead.
	batchMaxBytes = 3 << 20
	// batchMaxBlobs caps the number of blobs in one batch.
	batchMaxBlobs = 256
	// batchMaxInflight is the number of concurrent BatchReadBlobs calls.
	// It must be high enough that blocking callers (FUSE readers) are not
	// throttled below the parallelism they had with per-blob fetches:
	// with shallow queues the conveyor degenerates into parallel
	// small-batch calls, which is the optimal shape there, and with deep
	// queues each call carries a full batch.
	batchMaxInflight = 64
	// batchMinBlobs is the batch size below which an urgent dispatch
	// waits for the queue to grow, as long as another call is already in
	// flight and the oldest queued fetch is younger than
	// batchAssembleDelay. This keeps a burst of arrivals from fragmenting
	// into slot-wasting tiny batches.
	batchMinBlobs = 32
	// batchAssembleDelay bounds how long an urgent fetch can wait for its
	// batch to fill. It only applies while other calls are in flight; an
	// urgent fetch hitting an idle batcher dispatches immediately.
	batchAssembleDelay = time.Millisecond
	// batchLazyDelay is the assembly window for lazy fetches (prefetch).
	// Nothing waits on them, so they can sit far longer than urgent
	// fetches; against a steady drizzle of registrations this is what
	// turns per-action pairs of blobs into full batches.
	batchLazyDelay = 50 * time.Millisecond
)

// pending is one queued blob and everyone waiting for it.
type pending struct {
	d          digest.Digest
	at         time.Time
	urgent     bool
	dispatched bool
	waiters    []chan error
}

// batcher coalesces concurrent small-blob fetches into BatchReadBlobs
// calls, deduplicating by digest. Urgent fetches (FUSE readers block on
// them) dispatch immediately on an idle batcher and wait at most
// batchAssembleDelay otherwise. Lazy fetches (prefetch) assemble for up to
// batchLazyDelay or a full batch, and ride along whenever an urgent batch
// dispatches with spare capacity. An urgent fetch for a digest that is
// queued lazily promotes it.
type batcher struct {
	store *Store

	mu       sync.Mutex
	index    map[string]*pending
	urgentQ  []*pending
	lazyQ    []*pending
	inflight int
	timer    *time.Timer
	timerDue time.Time
}

func newBatcher(s *Store) *batcher {
	return &batcher{store: s, index: make(map[string]*pending)}
}

// fetch queues one blob and blocks until it has been written to the store.
// Concurrent fetches for the same digest share one download.
func (b *batcher) fetch(ctx context.Context, d digest.Digest, urgent bool) error {
	errc := make(chan error, 1)
	b.mu.Lock()
	if p, ok := b.index[d.Hash]; ok {
		p.waiters = append(p.waiters, errc)
		if urgent && !p.urgent {
			p.urgent = true
			p.at = time.Now()
			b.urgentQ = append(b.urgentQ, p)
		}
	} else {
		p := &pending{d: d, at: time.Now(), urgent: urgent, waiters: []chan error{errc}}
		b.index[d.Hash] = p
		if urgent {
			b.urgentQ = append(b.urgentQ, p)
		} else {
			b.lazyQ = append(b.lazyQ, p)
		}
	}
	b.dispatchLocked(ctx)
	b.mu.Unlock()
	return <-errc
}

// pruneQ drops entries that no longer belong at the queue head: dispatched
// ones, and promoted ones when skipUrgent is set (they live in urgentQ now).
func pruneQ(q []*pending, skipUrgent bool) []*pending {
	for len(q) > 0 && (q[0].dispatched || (skipUrgent && q[0].urgent)) {
		q = q[1:]
	}
	return q
}

// dispatchLocked starts batch calls while capacity and due work remain, and
// keeps the assembly timer armed for whatever stays queued.
func (b *batcher) dispatchLocked(ctx context.Context) {
	for b.inflight < batchMaxInflight {
		b.urgentQ = pruneQ(b.urgentQ, false)
		b.lazyQ = pruneQ(b.lazyQ, true)
		nU, nL := len(b.urgentQ), len(b.lazyQ)
		if nU+nL == 0 {
			break
		}
		urgentDue := nU > 0 && (b.inflight == 0 || nU >= batchMinBlobs ||
			time.Since(b.urgentQ[0].at) >= batchAssembleDelay)
		lazyDue := nL >= batchMaxBlobs ||
			(nL > 0 && time.Since(b.lazyQ[0].at) >= batchLazyDelay)
		if !urgentDue && !lazyDue {
			break
		}
		var batch []*pending
		var bytes int64
		take := func(q []*pending, skipUrgent bool) []*pending {
			for len(q) > 0 && len(batch) < batchMaxBlobs {
				p := q[0]
				if p.dispatched || (skipUrgent && p.urgent) {
					q = q[1:]
					continue
				}
				if len(batch) > 0 && bytes+p.d.SizeBytes > batchMaxBytes {
					break
				}
				// Removing the entry freezes p.waiters: results can
				// then be delivered without holding the lock. A new
				// fetch for the same digest while this one is in
				// flight starts its own (rare, harmless) call.
				p.dispatched = true
				delete(b.index, p.d.Hash)
				bytes += p.d.SizeBytes
				batch = append(batch, p)
				q = q[1:]
			}
			return q
		}
		b.urgentQ = take(b.urgentQ, false)
		// Lazy fetches ride along on every dispatch with spare capacity.
		b.lazyQ = take(b.lazyQ, true)
		if len(batch) == 0 {
			break
		}
		b.inflight++
		go b.run(ctx, batch)
	}

	// Held-back queues need the timer to force them out at their
	// deadline; queues blocked only on inflight slots are dispatched by
	// the next completion.
	var due time.Time
	if len(b.urgentQ) > 0 {
		due = b.urgentQ[0].at.Add(batchAssembleDelay)
	}
	if len(b.lazyQ) > 0 {
		if d := b.lazyQ[0].at.Add(batchLazyDelay); due.IsZero() || d.Before(due) {
			due = d
		}
	}
	if !due.IsZero() && b.inflight < batchMaxInflight {
		if b.timer == nil || due.Before(b.timerDue) {
			if b.timer != nil {
				b.timer.Stop()
			}
			b.timerDue = due
			b.timer = time.AfterFunc(max(time.Until(due), 0), func() {
				b.mu.Lock()
				b.timer = nil
				b.dispatchLocked(context.Background())
				b.mu.Unlock()
			})
		}
	} else if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}

// run performs one BatchReadBlobs call and delivers per-blob results.
func (b *batcher) run(ctx context.Context, batch []*pending) {
	t0 := time.Now()
	blobs := make([]digest.Digest, len(batch))
	for i, p := range batch {
		blobs[i] = p.d
	}
	// Fetches persist in the shared store, so they outlive any single
	// caller's context.
	results, err := b.store.client.BatchGet(context.WithoutCancel(ctx), blobs, "file")
	var fetchedBytes int64
	for i, p := range batch {
		var werr error
		switch {
		case err != nil:
			werr = err
		case results[i].Err != nil:
			werr = results[i].Err
		default:
			werr = b.store.writeBlobFile(p.d, results[i].Data)
		}
		// Wake this blob's waiters before writing the next blob.
		for _, w := range p.waiters {
			w <- werr
		}
		if werr == nil {
			fetchedBytes += p.d.SizeBytes
			b.store.metrics.Record("cas_fetch", time.Since(t0), p.d.SizeBytes)
		}
	}
	if err == nil {
		b.store.metrics.Record("cas_batch_read", time.Since(t0), fetchedBytes)
		logf.Debugf("FUSE: Batch-fetched %d blobs (%d bytes) in %v", len(batch), fetchedBytes, time.Since(t0))
	}
	b.mu.Lock()
	b.inflight--
	b.dispatchLocked(ctx)
	b.mu.Unlock()
}
