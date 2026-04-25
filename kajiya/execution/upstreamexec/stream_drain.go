// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec

import (
	"context"
	"time"
)

// defaultStreamDrainTimeout bounds how long drainStream waits for a server's
// trailing EOF after the caller already has the result. The fast path is
// sub-millisecond (the trailer is normally buffered client-side by the time
// we get here), so this only matters for a misbehaving peer that stops
// sending without closing the stream.
const defaultStreamDrainTimeout = 500 * time.Millisecond

// drainStream runs drain in a goroutine bounded by timeout. Returns true if
// drain finished within the timeout, false if it timed out (in which case
// cancel was invoked to unblock the goroutine and drainStream waited for it
// to return — so the caller can safely close any resource drain was using).
//
// API note: drain is a `func()` rather than `func(context.Context)` because
// the only thing it can actually do is call stream.Recv() in a loop, and
// gRPC's ClientStream.Recv is bound to the context that opened the stream
// (no per-call ctx). The way to unblock it is to cancel that context —
// which is exactly what `cancel` does. A separate timeout-context inside
// drainStream couldn't reach the stream.
//
// Ported from Siso's reapi/stream_drain.go (Chromium-Review 1d2e8352). The
// motivating bug is the same: returning early from a server-streaming RPC
// after the result is in hand and then cancelling the stream context causes
// grpc to report the otherwise-successful call as Canceled to the server.
// Draining first lets the server's trailing metadata + EOF arrive cleanly.
func drainStream(timeout time.Duration, cancel context.CancelFunc, drain func()) bool {
	if timeout <= 0 {
		timeout = defaultStreamDrainTimeout
	}
	done := make(chan struct{})
	go func() {
		drain()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
	}
	if cancel == nil {
		return false
	}
	cancel()
	<-done
	return false
}
