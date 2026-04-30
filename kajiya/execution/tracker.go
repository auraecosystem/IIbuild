// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execution

import (
	"context"
	"sync"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
func (t *opTracker) snapshot() (op *longrunningpb.Operation, done bool, ch chan struct{}, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.op, t.done, t.waiters, t.err
}

// streamTo sends the current snapshot, then every subsequent advance, until
// the tracker is done or ctx is cancelled. It returns the tracker's terminal
// error on completion or any error returned by send. The same op message is
// never sent twice.
//
// On ctx cancellation streamTo returns codes.Aborted, not ctx.Err() and not
// nil. The worker is detached and continues to run; the client (or a different
// client with the same operation name) is expected to reconnect via
// WaitExecution. Choice of code matters because Bazel-style retriers
// (Siso reapi/exec.go retryLoop, retry.retriableError) classify on it:
//   - returning ctx.Err() yields codes.Canceled, which is a hard terminal
//     break — no retry, despite the action still running.
//   - returning nil yields a clean stream close, which the client surfaces
//     as io.EOF (no Done op received). status.FromError(io.EOF) is Unknown
//     for a non-grpc error, and retry.retriableError treats non-grpc
//     Unknown as non-retriable, so the client also gives up.
//   - codes.Aborted is in retry.retriableError's retry set, falls through
//     exec.go's retryLoop switch to backoff, and matches REAPI semantics
//     ("operation aborted; reconnect").
func (t *opTracker) streamTo(ctx context.Context, send func(*longrunningpb.Operation) error) error {
	var lastSent *longrunningpb.Operation
	for {
		op, done, ch, terminalErr := t.snapshot()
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
			return status.Error(codes.Aborted, "stream aborted; action continues, reconnect via WaitExecution")
		}
	}
}
