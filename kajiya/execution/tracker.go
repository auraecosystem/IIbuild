// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execution

import (
	"context"
	"sync"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
)

// opTracker holds the in-memory state of a single Execute operation. It is
// the rendezvous point between the worker goroutine that runs the action and
// any number of subscriber streams (the original Execute RPC, plus any
// WaitExecution RPCs that reconnect after the original stream is gone).
//
// The worker calls advance() on each stage transition; subscribers call
// streamTo() to receive the current snapshot followed by every subsequent
// update until the operation is done.
//
// Synchronization uses the standard "broadcast via close" idiom: writes to
// state are guarded by mu; the waiters channel is closed under mu on every
// advance and immediately replaced. Subscribers always re-snapshot under mu
// after waking, so they never act on a stale (op, done) pair.
type opTracker struct {
	mu      sync.Mutex
	name    string                   // "operations/<uuid>"
	op      *longrunningpb.Operation // most recent message; Done=false until completion
	err     error                    // sticky terminal error; nil on success
	done    bool
	waiters chan struct{} // closed-and-replaced under mu on each advance
}

// newOpTracker creates a tracker pre-populated with the initial Operation
// message that subscribers should see immediately on attach.
func newOpTracker(name string, initial *longrunningpb.Operation) *opTracker {
	return &opTracker{
		name:    name,
		op:      initial,
		waiters: make(chan struct{}),
	}
}

// advance records a new state for the tracker and wakes all current
// subscribers. If terminalErr is non-nil or done is true, the tracker is
// considered finished and no further advance() calls are expected. op may be
// nil when reporting a terminal error that has no corresponding Operation
// message — subscribers will surface the err instead.
func (t *opTracker) advance(op *longrunningpb.Operation, done bool, terminalErr error) {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	if op != nil {
		t.op = op
	}
	if terminalErr != nil {
		t.err = terminalErr
		t.done = true
	} else if done {
		t.done = true
	}
	prev := t.waiters
	t.waiters = make(chan struct{})
	t.mu.Unlock()
	close(prev)
}

// snapshot returns the current operation, terminal flags, and the channel
// that will be closed on the next advance. Callers should re-snapshot after
// the channel fires; they should never act on the returned channel without
// having read the (op, done, err) tuple under the same lock acquisition.
func (t *opTracker) snapshot() (op *longrunningpb.Operation, done bool, err error, ch chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.op, t.done, t.err, t.waiters
}

// streamTo sends the current snapshot, then every subsequent advance, until
// the tracker is done or ctx is cancelled. It returns the tracker's terminal
// error on completion or any error returned by send. The same op message is
// never sent twice.
//
// On ctx cancellation streamTo returns nil rather than ctx.Err(): the worker
// is detached and continues to run, so the client (or a different client with
// the same operation name) is expected to reconnect via WaitExecution. Per
// REAPI, the server signals "stream interrupted, action continues" with a
// graceful close; reporting Canceled to the client trips Bazel-style retriers
// that treat Canceled as terminal (see Siso reapi/exec.go retryLoop).
func (t *opTracker) streamTo(ctx context.Context, send func(*longrunningpb.Operation) error) error {
	var lastSent *longrunningpb.Operation
	for {
		op, done, terminalErr, ch := t.snapshot()
		if op != nil && op != lastSent {
			if err := send(op); err != nil {
				return err
			}
			lastSent = op
		}
		if done {
			return terminalErr
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil
		}
	}
}
