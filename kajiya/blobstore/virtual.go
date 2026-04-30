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

// virtualPresenceTTL is how long an idle invocation's virtual-presence set is
// retained before the sweeper drops it. One hour is generous enough that a
// long-running build won't have its virtual view garbage-collected mid-flight,
// while still bounding memory growth across many invocations.
const virtualPresenceTTL = 1 * time.Hour

// virtualPresenceSweepInterval is how often the sweeper goroutine wakes up to
// look for invocations to evict.
const virtualPresenceSweepInterval = 5 * time.Minute

// VirtualPresence tracks per-invocation "virtual" CAS presence for the
// --simulate_empty_cas benchmark mode. A blob is considered virtually present
// for an invocation iff it has been uploaded by the client (BatchUpdateBlobs
// or ByteStream Write) or produced by an action (cache-hit result or
// freshly-executed result) during that invocation.
//
// CAS RPC handlers consult this view instead of the on-disk CAS so the client
// observes a freshly-empty server at the start of every build, even when the
// real on-disk CAS already has the blobs cached from a prior build.
//
// Invocations are keyed by RequestMetadata.tool_invocation_id; a client that
// doesn't attach RequestMetadata is folded into the empty-string key.
//
// VirtualPresence is safe for concurrent use.
type VirtualPresence struct {
	ttl time.Duration
	now func() time.Time

	mu   sync.Mutex
	invs map[string]*invocationState
}

// invocationState holds the virtual-presence set for a single
// tool_invocation_id. lastSeen is updated on every Has/MarkPresent call; the
// sweeper drops entries that haven't been touched for ttl.
type invocationState struct {
	mu       sync.Mutex
	present  map[digest.Digest]struct{}
	lastSeen time.Time
}

// NewVirtualPresence returns a tracker with a background sweeper that evicts
// idle invocations. The sweeper runs until ctx is cancelled.
func NewVirtualPresence(ctx context.Context) *VirtualPresence {
	v := &VirtualPresence{
		ttl:  virtualPresenceTTL,
		now:  time.Now,
		invs: make(map[string]*invocationState),
	}
	go v.runSweeper(ctx)
	return v
}

// stateFor returns the per-invocation state, creating it on first access. The
// caller receives an unlocked invocationState; callers must take inv.mu before
// touching inv.present.
func (v *VirtualPresence) stateFor(invID string) *invocationState {
	v.mu.Lock()
	defer v.mu.Unlock()
	inv, ok := v.invs[invID]
	if !ok {
		inv = &invocationState{
			present: make(map[digest.Digest]struct{}),
		}
		v.invs[invID] = inv
	}
	return inv
}

// Has reports whether d is virtually present for invID. The empty blob is
// always reported as present, matching REAPI client expectations.
func (v *VirtualPresence) Has(invID string, d digest.Digest) bool {
	if d == digest.Empty {
		return true
	}
	inv := v.stateFor(invID)
	inv.mu.Lock()
	defer inv.mu.Unlock()
	inv.lastSeen = v.now()
	_, ok := inv.present[d]
	return ok
}

// MarkPresent records that the listed digests are now virtually present for
// invID. Digests equal to digest.Empty are silently ignored (Has returns true
// for them unconditionally).
func (v *VirtualPresence) MarkPresent(invID string, ds ...digest.Digest) {
	if len(ds) == 0 {
		return
	}
	inv := v.stateFor(invID)
	inv.mu.Lock()
	defer inv.mu.Unlock()
	inv.lastSeen = v.now()
	for _, d := range ds {
		if d == digest.Empty {
			continue
		}
		inv.present[d] = struct{}{}
	}
}

// runSweeper evicts invocations whose lastSeen is older than ttl. Cancelled
// when the context passed to NewVirtualPresence is cancelled.
func (v *VirtualPresence) runSweeper(ctx context.Context) {
	t := time.NewTicker(virtualPresenceSweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			v.sweep()
		}
	}
}

// sweep removes invocations that have been idle for at least ttl. Exported
// for tests via the (small) sweepOnce helper below.
func (v *VirtualPresence) sweep() {
	cutoff := v.now().Add(-v.ttl)
	v.mu.Lock()
	defer v.mu.Unlock()
	for id, inv := range v.invs {
		inv.mu.Lock()
		idle := inv.lastSeen.Before(cutoff)
		inv.mu.Unlock()
		if idle {
			delete(v.invs, id)
		}
	}
}
