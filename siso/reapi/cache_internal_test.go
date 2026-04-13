// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/reapi/digest"
)

// ctxBlockedReader mimics what a gRPC ByteStream reader returns when
// the stream's context is cancelled mid-stream: Read blocks until ctx
// is cancelled, then returns a status error with codes.Canceled,
// regardless of the cancellation cause. This is the precise grpc-go
// behavior the production path must cope with.
type ctxBlockedReader struct {
	ctx context.Context
}

func (r *ctxBlockedReader) Read([]byte) (int, error) {
	<-r.ctx.Done()
	return 0, status.FromContextError(r.ctx.Err()).Err()
}

// TestDigestSourceReader_Read_WatchdogAbortedSurface verifies that when
// the inactivity watchdog fires mid-read, digestSourceReader.Read
// surfaces the Aborted cause to the caller rather than the grpc-level
// Canceled that grpc-go reports for any cancelled-context stream.
//
// Without the translation, retry.Do in digest.DataToBytes sees the
// non-retryable Canceled and fails the step. The production symptom
// observed when the ByteStream read watchdog was first introduced was
// "gcc-deps: failed to get depfile ... code = Canceled" for a depfile
// whose only problem was a transient first-byte stall under high
// concurrency.
//
// Runs in synctest so the watchdog fires in virtual time (at exactly
// firstByteBudget after arming) with no wall-clock wait.
func TestDigestSourceReader_Read_WatchdogAbortedSurface(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// An empty Client has opt.compressor == IDENTITY, so
		// newDecoder returns a NopCloser over pr and the watchdog
		// wraps the raw reader directly. Matches the uncompressed
		// ByteStream.Read path that small depfiles take.
		c := &Client{}
		ctx, cancelCause := context.WithCancelCause(context.Background())
		cancel := func() { cancelCause(nil) }
		defer cancel()

		d := digest.Digest{Hash: "depfile", SizeBytes: 512}
		raw := &ctxBlockedReader{ctx: ctx}
		pr := c.startReadWatchdog(ctx, cancelCause, raw, d,
			watchdogTestFirstByteBudget, watchdogTestStallBudget)
		rd, err := c.newDecoder(pr, d)
		if err != nil {
			t.Fatalf("newDecoder: %v", err)
		}
		r := &digestSourceReader{r: rd, ctx: ctx, c: c, cancel: cancel}

		buf := make([]byte, d.SizeBytes)
		_, err = io.ReadFull(r, buf)
		if err == nil {
			t.Fatalf("io.ReadFull succeeded unexpectedly")
		}
		if got := status.Code(err); got != codes.Aborted {
			t.Errorf("io.ReadFull err code = %v, want %v (err=%v, cause=%v)",
				got, codes.Aborted, err, context.Cause(ctx))
		}
		if !strings.Contains(err.Error(), "no first byte") {
			t.Errorf("err = %q, want to contain %q", err.Error(), "no first byte")
		}
	})
}
