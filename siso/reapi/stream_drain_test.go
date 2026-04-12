// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// TestDrainStream_Timeout verifies that drainStream returns after the
// timeout when drain would block forever and no cancel is provided,
// leaving the goroutine running in the background.
func TestDrainStream_Timeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		t.Cleanup(func() { close(block) })

		start := time.Now()
		drainStream(100*time.Millisecond, nil, func() {
			<-block
		})
		elapsed := time.Since(start)

		if elapsed != 100*time.Millisecond {
			t.Errorf("drainStream returned after %v, want 100ms", elapsed)
		}
	})
}

// TestDrainStream_DefaultTimeout verifies the <=0 fallback to the
// defaultStreamDrainTimeout.
func TestDrainStream_DefaultTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		t.Cleanup(func() { close(block) })

		start := time.Now()
		drainStream(0, nil, func() {
			<-block
		})
		elapsed := time.Since(start)

		if elapsed != defaultStreamDrainTimeout {
			t.Errorf("drainStream returned after %v, want %v default", elapsed, defaultStreamDrainTimeout)
		}
	})
}

// TestDrainStream_FastPath verifies that drainStream returns
// immediately when drain finishes before the timeout.
func TestDrainStream_FastPath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		drainStream(5*time.Second, nil, func() {
			// returns immediately
		})
		elapsed := time.Since(start)

		if elapsed != 0 {
			t.Errorf("drainStream returned after %v, want 0", elapsed)
		}
	})
}

// TestDrainStream_PreemptOnTimeout verifies that when drain blocks
// past the timeout and cancel is non-nil, drainStream invokes cancel
// to unblock drain and waits for the goroutine to return before
// returning itself.
func TestDrainStream_PreemptOnTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())

		start := time.Now()
		drainStream(100*time.Millisecond, cancel, func() {
			<-ctx.Done()
		})
		elapsed := time.Since(start)

		if elapsed != 100*time.Millisecond {
			t.Errorf("drainStream returned after %v, want 100ms", elapsed)
		}
		if ctx.Err() == nil {
			t.Errorf("cancel was not invoked; ctx.Err() is nil")
		}
	})
}
