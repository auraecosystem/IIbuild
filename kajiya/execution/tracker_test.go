// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execution

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// opNamed builds a placeholder Operation with a stable identifier in
// op.Name so tests can assert on which message a subscriber received.
func opNamed(tag string) *longrunningpb.Operation {
	return &longrunningpb.Operation{Name: tag}
}

// collectAll subscribes to tr and returns every Operation it receives, in
// order, along with the terminal error returned by streamTo.
func collectAll(t *testing.T, tr *opTracker) ([]*longrunningpb.Operation, error) {
	t.Helper()
	var got []*longrunningpb.Operation
	err := tr.streamTo(context.Background(), func(op *longrunningpb.Operation) error {
		got = append(got, op)
		return nil
	})
	return got, err
}

// subscribeSerialized starts a streamTo goroutine that pushes each received
// Operation onto recv and blocks (consuming from ack) before pulling the
// next snapshot. The test gains a deterministic interleaving point: drive
// the next advance only after consuming the previous receive.
//
// This mirrors what real subscribers do — read, process, then re-snapshot —
// but lets the test pace the worker so we can assert on every stage.
func subscribeSerialized(t *testing.T, tr *opTracker) (recv chan *longrunningpb.Operation, ack chan struct{}, done chan error) {
	t.Helper()
	recv = make(chan *longrunningpb.Operation)
	ack = make(chan struct{})
	done = make(chan error, 1)
	go func() {
		err := tr.streamTo(context.Background(), func(op *longrunningpb.Operation) error {
			recv <- op
			<-ack
			return nil
		})
		close(recv)
		done <- err
	}()
	return recv, ack, done
}

// TestTracker_SubscribeBeforeAdvance covers the typical Execute case: a
// subscriber attaches first, the worker drives the lifecycle, the
// subscriber receives the initial snapshot followed by every transition.
func TestTracker_SubscribeBeforeAdvance(t *testing.T) {
	tr := newOpTracker("operations/x", opNamed("cache"))
	recv, ack, done := subscribeSerialized(t, tr)

	expect := func(want string) {
		t.Helper()
		select {
		case op := <-recv:
			if op == nil || op.Name != want {
				t.Fatalf("got op %v, want %q", op, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("timeout waiting for %q", want)
		}
		ack <- struct{}{}
	}
	expect("cache")
	tr.advance(opNamed("queued"), false, nil)
	expect("queued")
	tr.advance(opNamed("executing"), false, nil)
	expect("executing")
	tr.advance(opNamed("completed"), true, nil)
	expect("completed")

	if err := <-done; err != nil {
		t.Errorf("streamTo err = %v, want nil", err)
	}
}

// TestTracker_SubscribeAfterAdvance: a subscriber that joins late must
// receive the *current* snapshot first (not replay history), then every
// subsequent update through completion.
func TestTracker_SubscribeAfterAdvance(t *testing.T) {
	tr := newOpTracker("operations/x", opNamed("cache"))
	tr.advance(opNamed("queued"), false, nil)
	tr.advance(opNamed("executing"), false, nil)

	recv, ack, done := subscribeSerialized(t, tr)

	op := <-recv
	if op == nil || op.Name != "executing" {
		t.Fatalf("first received op = %v, want %q (the current snapshot, not replayed history)", op, "executing")
	}
	ack <- struct{}{}

	tr.advance(opNamed("completed"), true, nil)
	op = <-recv
	if op == nil || op.Name != "completed" {
		t.Fatalf("second received op = %v, want %q", op, "completed")
	}
	ack <- struct{}{}

	if err := <-done; err != nil {
		t.Errorf("streamTo err = %v, want nil", err)
	}
}

// TestTracker_SubscribeAfterDone: a late subscriber to a completed
// operation should receive exactly the final op and the terminal error
// (nil for success), without blocking.
func TestTracker_SubscribeAfterDone(t *testing.T) {
	tr := newOpTracker("operations/x", opNamed("cache"))
	tr.advance(opNamed("completed"), true, nil)

	ops, err := collectAll(t, tr)
	if err != nil {
		t.Fatalf("streamTo err = %v, want nil", err)
	}
	if len(ops) != 1 || ops[0].Name != "completed" {
		t.Errorf("ops = %v, want [completed]", opTags(ops))
	}
}

// TestTracker_TerminalError: a worker that fails the operation should
// surface the same error to every subscriber, regardless of whether they
// joined before or after the failure.
func TestTracker_TerminalError(t *testing.T) {
	tr := newOpTracker("operations/x", opNamed("cache"))
	wantErr := errors.New("boom")

	earlyDone := make(chan error, 1)
	go func() {
		_, err := collectAll(t, tr)
		earlyDone <- err
	}()

	waitForFirstOp(t, tr)
	tr.advance(nil, true, wantErr)

	if got := <-earlyDone; !errors.Is(got, wantErr) {
		t.Errorf("early subscriber err = %v, want %v", got, wantErr)
	}

	// Late subscriber sees the same error and the most recent (pre-error)
	// op snapshot, not the error op (which is nil here).
	_, lateErr := collectAll(t, tr)
	if !errors.Is(lateErr, wantErr) {
		t.Errorf("late subscriber err = %v, want %v", lateErr, wantErr)
	}
}

// TestTracker_CtxCancel: cancelling a subscriber's context must return
// codes.Aborted from streamTo (the worker is detached and the client is
// expected to reconnect via WaitExecution) without affecting other
// subscribers or the tracker's eventual completion.
func TestTracker_CtxCancel(t *testing.T) {
	tr := newOpTracker("operations/x", opNamed("cache"))

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan error, 1)
	go func() {
		err := tr.streamTo(cancelCtx, func(*longrunningpb.Operation) error { return nil })
		cancelled <- err
	}()

	survivor := make(chan error, 1)
	go func() {
		_, err := collectAll(t, tr)
		survivor <- err
	}()

	waitForFirstOp(t, tr)
	cancel()

	if err := <-cancelled; status.Code(err) != codes.Aborted {
		t.Errorf("cancelled subscriber err = %v (code %v), want codes.Aborted", err, status.Code(err))
	}

	tr.advance(opNamed("completed"), true, nil)
	if err := <-survivor; err != nil {
		t.Errorf("survivor err = %v, want nil", err)
	}
}

// TestTracker_ConcurrentSubscribers: multiple subscribers must each see
// the full progression (up to whatever they snapshot on attach).
func TestTracker_ConcurrentSubscribers(t *testing.T) {
	tr := newOpTracker("operations/x", opNamed("cache"))

	const n = 8
	var wg sync.WaitGroup
	results := make([][]*longrunningpb.Operation, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ops, _ := collectAll(t, tr)
			results[i] = ops
		}(i)
	}

	tr.advance(opNamed("queued"), false, nil)
	tr.advance(opNamed("executing"), false, nil)
	tr.advance(opNamed("completed"), true, nil)
	wg.Wait()

	for i, ops := range results {
		// Subscribers may miss intermediate stages depending on scheduling
		// (e.g. wake up on "queued" but the next snapshot already shows
		// "executing"). The contract is: in-order, no duplicates, ends at
		// "completed".
		if len(ops) == 0 || ops[len(ops)-1].Name != "completed" {
			t.Errorf("subscriber %d: ops = %v, want last = completed", i, opTags(ops))
		}
		if !isInOrder(ops) {
			t.Errorf("subscriber %d: ops out of order: %v", i, opTags(ops))
		}
	}
}

// TestTracker_AdvanceAfterDoneIsNoop: a stray advance after the tracker is
// done must not unblock new advances or change the recorded state.
func TestTracker_AdvanceAfterDoneIsNoop(t *testing.T) {
	tr := newOpTracker("operations/x", opNamed("cache"))
	tr.advance(opNamed("completed"), true, nil)
	tr.advance(opNamed("ghost"), true, errors.New("late"))

	ops, err := collectAll(t, tr)
	if err != nil {
		t.Errorf("err = %v, want nil (late advance must not overwrite terminal state)", err)
	}
	if len(ops) != 1 || ops[0].Name != "completed" {
		t.Errorf("ops = %v, want [completed]", opTags(ops))
	}
}

// waitForFirstOp blocks until at least one Operation is observable on the
// tracker. Used to defeat the race between subscriber goroutine startup
// and the test's first advance call.
func waitForFirstOp(t *testing.T, tr *opTracker) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		op, _, _, _ := tr.snapshot()
		if op != nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no op observable on tracker after 1s")
}

func opTags(ops []*longrunningpb.Operation) []string {
	tags := make([]string, len(ops))
	for i, op := range ops {
		tags[i] = op.Name
	}
	return tags
}

// isInOrder verifies that the subscriber's stage sequence is monotonic in
// the canonical order. The test feeds tags drawn from a small ordered
// alphabet, so we can encode that order as a map.
func isInOrder(ops []*longrunningpb.Operation) bool {
	rank := map[string]int{"cache": 0, "queued": 1, "executing": 2, "completed": 3}
	last := -1
	for _, op := range ops {
		r, ok := rank[op.Name]
		if !ok {
			return false
		}
		if r < last {
			return false
		}
		last = r
	}
	return true
}
