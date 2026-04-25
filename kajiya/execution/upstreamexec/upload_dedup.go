// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec

import (
	"context"
	"errors"
	"fmt"

	"go.chromium.org/build/kajiya/digest"
)

// uploadOp coordinates a single in-flight upload across goroutines. The
// goroutine that wins the LoadOrStore race on knownPresent owns the upload
// and must call settleClaim when it finishes; other goroutines that find an
// existing uploadOp wait on `done` and read `err` once it's closed.
//
// Modelled after Siso's reapi.uploadOp (chromium-review 6347896). Kajiya's
// version is per-Execute rather than per-UploadAll, but the lifecycle is
// identical: at most one writer, many readers, single-shot transition.
type uploadOp struct {
	done chan struct{}
	err  error // safe to read once done is closed
}

func newUploadOp() *uploadOp {
	return &uploadOp{done: make(chan struct{})}
}

// errUploadAborted is the error settleClaim records when the owning Execute
// call returns without explicitly resolving a claim — typically because an
// earlier RPC failed and the deferred cleanup is unwinding.
var errUploadAborted = errors.New("upload aborted before completion")

// claimDigests partitions `inputs` into three buckets according to what the
// presence cache says:
//
//   - newBlobs: this goroutine just won the LoadOrStore race for these
//     digests. It now owns the upload claim and must call settleClaim on
//     each entry before returning (success or failure).
//   - pendingBlobs: another goroutine is currently uploading these digests.
//     Caller should wait on the uploadOp's done channel via waitPending.
//   - already-present digests are silently consumed (no work needed).
func (e *Executor) claimDigests(inputs []digest.Digest) (newBlobs, pendingBlobs map[digest.Digest]*uploadOp) {
	newBlobs = make(map[digest.Digest]*uploadOp)
	pendingBlobs = make(map[digest.Digest]*uploadOp)
	for _, d := range inputs {
		v, loaded := e.knownPresent.LoadOrStore(d, newUploadOp())
		if !loaded {
			newBlobs[d] = v.(*uploadOp)
			continue
		}
		switch x := v.(type) {
		case bool:
			// Already confirmed present — nothing to do.
		case *uploadOp:
			pendingBlobs[d] = x
		}
	}
	return newBlobs, pendingBlobs
}

// settleClaim transitions an uploadOp the caller owned. On success the
// presence cache entry flips from *uploadOp -> true (memoized present); on
// failure the entry is removed so future Execute calls can retry. Either
// way the uop's done channel is closed so any waiters unblock.
func (e *Executor) settleClaim(d digest.Digest, uop *uploadOp, err error) {
	uop.err = err
	if err == nil {
		e.knownPresent.CompareAndSwap(d, uop, true)
	} else {
		// Use CompareAndDelete so we don't accidentally evict a different
		// uploadOp (e.g. one a recovery path installed after we lost ours).
		e.knownPresent.CompareAndDelete(d, uop)
	}
	close(uop.done)
}

// settleAll calls settleClaim on every entry of m with the given error,
// then clears the map. Safe to call from a deferred cleanup with err=nil
// at the end (already-empty map is a no-op).
func (e *Executor) settleAll(m map[digest.Digest]*uploadOp, err error) {
	for d, uop := range m {
		e.settleClaim(d, uop, err)
		delete(m, d)
	}
}

// waitPending blocks until each uop in `pending` is resolved, returning the
// first error any of them surfaced. ctx cancellation aborts early.
func waitPending(ctx context.Context, pending map[digest.Digest]*uploadOp) error {
	for d, uop := range pending {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-uop.done:
			if uop.err != nil {
				return fmt.Errorf("upload of %s by another goroutine: %w", d, uop.err)
			}
		}
	}
	return nil
}
