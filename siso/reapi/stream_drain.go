// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"
	"time"
)

// defaultStreamDrainTimeout bounds how long drainStream waits for a
// server's trailing EOF after the caller already has the result.
// The fast path is sub-millisecond (trailer is normally buffered
// client side by the time we get here), so this only matters for a
// misbehaving peer that stops sending without closing the stream.
const defaultStreamDrainTimeout = 500 * time.Millisecond

// drainStream runs drain in a goroutine bounded by timeout. If drain
// finishes within timeout, drainStream returns and the caller can
// safely touch any resource drain was using.
//
// On timeout, behaviour depends on cancel:
//   - non-nil: cancel is invoked to unblock the stream drain was
//     reading from, and drainStream waits for the goroutine to
//     return. Guarantees drain has returned by the time drainStream
//     does.
//   - nil: drainStream returns immediately, leaving the goroutine
//     running. The caller is responsible for ensuring it eventually
//     terminates, typically via an enclosing context cancel.
func drainStream(timeout time.Duration, cancel context.CancelFunc, drain func()) {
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
		return
	case <-time.After(timeout):
	}
	if cancel == nil {
		return
	}
	cancel()
	<-done
}
