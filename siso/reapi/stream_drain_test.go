// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestDrainStream_Timeout verifies that drainStream returns after the
// timeout when the drain function would otherwise block forever, as
// happens with a server that never sends EOF.
func TestDrainStream_Timeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		t.Cleanup(func() { close(block) })

		start := time.Now()
		drainStream(100*time.Millisecond, func() {
			<-block
		})
		elapsed := time.Since(start)

		if elapsed != 100*time.Millisecond {
			t.Errorf("drainStream returned after %v, want 100ms", elapsed)
		}
	})
}

// TestDrainStream_DefaultTimeout verifies the <=0 fallback to 1s.
func TestDrainStream_DefaultTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		t.Cleanup(func() { close(block) })

		start := time.Now()
		drainStream(0, func() {
			<-block
		})
		elapsed := time.Since(start)

		if elapsed != 1*time.Second {
			t.Errorf("drainStream returned after %v, want 1s default", elapsed)
		}
	})
}

// TestDrainStream_FastPath verifies that drainStream returns
// immediately when drain finishes before the timeout.
func TestDrainStream_FastPath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		drainStream(5*time.Second, func() {
			// returns immediately
		})
		elapsed := time.Since(start)

		if elapsed != 0 {
			t.Errorf("drainStream returned after %v, want 0", elapsed)
		}
	})
}
