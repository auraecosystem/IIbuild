// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"context"
	"sync"
	"time"

	"go.chromium.org/build/kajiya/digest"
)

// DedupChecker tracks, per tool_invocation_id, which digests the client has
// already asked about via FindMissingBlobs and which it has already uploaded
// via BatchUpdateBlobs or ByteStream Write. It is enabled by
// --strict_client_dedupe and is purely diagnostic: violations are logged but
// do not affect the response sent to the client. Used to verify that the
// client (e.g. Siso) is correctly deduplicating uploads across the
// invocation.
//
// Safe for concurrent use.
type DedupChecker struct {
	ttl time.Duration
	now func() time.Time

	mu   sync.Mutex
	invs map[string]*dedupInvocationState
}

type dedupInvocationState struct {
	mu       sync.Mutex
	queried  map[digest.Digest]struct{}
	uploaded map[digest.Digest]struct{}
	lastSeen time.Time
}

// NewDedupChecker returns a tracker with a background sweeper that evicts
// idle invocations (using the same TTL as VirtualPresence). The sweeper runs
// until ctx is cancelled.
func NewDedupChecker(ctx context.Context) *DedupChecker {
	d := &DedupChecker{
		ttl:  virtualPresenceTTL,
		now:  time.Now,
		invs: make(map[string]*dedupInvocationState),
	}
	go d.runSweeper(ctx)
	return d
}

func (d *DedupChecker) stateFor(invID string) *dedupInvocationState {
	d.mu.Lock()
	defer d.mu.Unlock()
	st, ok := d.invs[invID]
	if !ok {
		st = &dedupInvocationState{
			queried:  make(map[digest.Digest]struct{}),
			uploaded: make(map[digest.Digest]struct{}),
		}
		d.invs[invID] = st
	}
	return st
}

// NoteQuery records a FindMissingBlobs query for dg against invID and returns
// true if this is the first time we've seen the pair. A return of false means
// the client is asking about a digest it has already asked about in this
// invocation — indicating broken client-side dedupe.
func (d *DedupChecker) NoteQuery(invID string, dg digest.Digest) bool {
	st := d.stateFor(invID)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.lastSeen = d.now()
	if _, dup := st.queried[dg]; dup {
		return false
	}
	st.queried[dg] = struct{}{}
	return true
}

// NoteUpload records a successful upload of dg to invID and returns true if
// this is the first time we've seen the pair. A return of false means the
// client is uploading a digest it has already uploaded in this invocation.
func (d *DedupChecker) NoteUpload(invID string, dg digest.Digest) bool {
	st := d.stateFor(invID)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.lastSeen = d.now()
	if _, dup := st.uploaded[dg]; dup {
		return false
	}
	st.uploaded[dg] = struct{}{}
	return true
}

func (d *DedupChecker) runSweeper(ctx context.Context) {
	t := time.NewTicker(virtualPresenceSweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.sweep()
		}
	}
}

func (d *DedupChecker) sweep() {
	cutoff := d.now().Add(-d.ttl)
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, st := range d.invs {
		st.mu.Lock()
		idle := st.lastSeen.Before(cutoff)
		st.mu.Unlock()
		if idle {
			delete(d.invs, id)
		}
	}
}
