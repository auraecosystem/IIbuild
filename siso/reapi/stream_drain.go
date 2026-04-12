// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import "time"

// defaultStreamDrainTimeout bounds how long drainStream waits for a
// server's trailing EOF after the caller already has the result.
// The fast path is sub-millisecond (trailer is normally buffered
// client side by the time we get here), so this only matters for a
// misbehaving peer that stops sending without closing the stream.
const defaultStreamDrainTimeout = 1 * time.Second

// drainStream runs drain in a goroutine and waits for it to finish,
// but no longer than timeout. If timeout fires first, drainStream
// returns while the goroutine keeps running in the background. The
// goroutine itself is bounded by the stream's own context (captured
// inside drain), so it cannot leak indefinitely.
func drainStream(timeout time.Duration, drain func()) {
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
	case <-time.After(timeout):
	}
}
