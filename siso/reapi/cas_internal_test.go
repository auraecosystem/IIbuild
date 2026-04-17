// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/reapi/digest"
)

func TestCreateBatchReadBlobsRequests(t *testing.T) {
	tests := []struct {
		name          string
		digests       []digest.Digest
		responseLimit int64
		wantBatches   int
	}{
		{
			name:          "empty",
			digests:       nil,
			responseLimit: 1000,
			wantBatches:   0,
		},
		{
			name: "single blob",
			digests: []digest.Digest{
				{Hash: "a", SizeBytes: 100},
			},
			responseLimit: 1000,
			wantBatches:   1,
		},
		{
			name: "all fit in one batch",
			digests: []digest.Digest{
				{Hash: "a", SizeBytes: 100},
				{Hash: "b", SizeBytes: 200},
				{Hash: "c", SizeBytes: 300},
			},
			responseLimit: 1000,
			wantBatches:   1,
		},
		{
			name: "split into two batches by size",
			digests: []digest.Digest{
				{Hash: "a", SizeBytes: 600},
				{Hash: "b", SizeBytes: 600},
			},
			responseLimit: 1000,
			wantBatches:   2,
		},
		{
			name: "split by blob count limit",
			digests: func() []digest.Digest {
				var ds []digest.Digest
				for i := range 2500 {
					ds = append(ds, digest.Digest{Hash: string(rune(i)), SizeBytes: 10})
				}
				return ds
			}(),
			responseLimit: 10 * 1024 * 1024,
			wantBatches:   3, // 1000 + 1000 + 500
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			batches := createBatchReadBlobsRequests("test-instance", tt.digests, tt.responseLimit)
			if len(batches) != tt.wantBatches {
				t.Errorf("got %d batches, want %d", len(batches), tt.wantBatches)
				for i, b := range batches {
					t.Logf("  batch %d: %d digests", i, len(b.Digests))
				}
			}
			// Verify all digests are accounted for.
			total := 0
			for _, b := range batches {
				total += len(b.Digests)
				if b.InstanceName != "test-instance" {
					t.Errorf("batch InstanceName = %q, want %q", b.InstanceName, "test-instance")
				}
			}
			if total != len(tt.digests) {
				t.Errorf("total digests across batches = %d, want %d", total, len(tt.digests))
			}
		})
	}
}

// Watchdog tests use production-like budgets because synctest runs
// them in virtual time: no wall-clock sleep, deterministic fire-time
// assertions. The two values differ by >=3x so tests can unambiguously
// attribute a fire to either the first-byte or mid-stream branch.
const (
	watchdogTestFirstByteBudget = 5 * time.Second
	watchdogTestStallBudget     = 15 * time.Second
)

// eventStatsHandler is a stats.Handler that records AddEvent calls.
// All Handler methods are no-ops; only AddEvent is exercised by the
// watchdog.
type eventStatsHandler struct {
	mu     sync.Mutex
	events map[string]int64
}

func (e *eventStatsHandler) AddEvent(name string, delta int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.events == nil {
		e.events = map[string]int64{}
	}
	e.events[name] += delta
}

func (e *eventStatsHandler) count(name string) int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.events[name]
}

func (e *eventStatsHandler) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}
func (e *eventStatsHandler) HandleRPC(context.Context, stats.RPCStats) {}
func (e *eventStatsHandler) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}
func (e *eventStatsHandler) HandleConn(context.Context, stats.ConnStats) {}

// TestStartReadWatchdog_PreFirstByteStall covers the case where the
// server never sends the first response byte (pr.bytes stays at 0).
// Virtual time makes the fire time deterministic: the watchdog must
// fire at exactly firstByteBudget after arming.
func TestStartReadWatchdog_PreFirstByteStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Client{}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)

		d := digest.Digest{Hash: "abc", SizeBytes: 100}
		// Pass a nil reader; Read is never called because we only
		// exercise the watchdog goroutine that monitors pr.bytes.
		start := time.Now()
		c.startReadWatchdog(ctx, cancel, nil, d, watchdogTestFirstByteBudget, watchdogTestStallBudget)

		<-ctx.Done()
		elapsed := time.Since(start)

		cause := context.Cause(ctx)
		if got := status.Code(cause); got != codes.Aborted {
			t.Fatalf("cause code = %v, want %v (cause=%v)", got, codes.Aborted, cause)
		}
		if !strings.Contains(cause.Error(), "no first byte") {
			t.Errorf("cause message = %q, want to contain \"no first byte\"", cause.Error())
		}
		if elapsed != watchdogTestFirstByteBudget {
			t.Errorf("elapsed = %v, want exactly %v (first-byte budget)",
				elapsed, watchdogTestFirstByteBudget)
		}
	})
}

// TestStartReadWatchdog_MidStreamStall covers the case where some
// bytes flowed but then the stream wedged. The first wake happens at
// firstByteBudget (observes fresh bytes, switches to stall mode), the
// second wake at firstByteBudget+stallBudget sees no progress and
// fires with the mid-stream error message.
func TestStartReadWatchdog_MidStreamStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Client{}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)

		d := digest.Digest{Hash: "abc", SizeBytes: 10_000}
		start := time.Now()
		pr := c.startReadWatchdog(ctx, cancel, nil, d, watchdogTestFirstByteBudget, watchdogTestStallBudget)
		// Pre-populate progress. The watchdog goroutine is durably
		// blocked on its first time.After once we reach <-ctx.Done,
		// so this store is visible before virtual time advances.
		pr.bytes.Store(42)

		<-ctx.Done()
		elapsed := time.Since(start)

		cause := context.Cause(ctx)
		if got := status.Code(cause); got != codes.Aborted {
			t.Fatalf("cause code = %v, want %v (cause=%v)", got, codes.Aborted, cause)
		}
		if !strings.Contains(cause.Error(), "no bytes in") {
			t.Errorf("cause message = %q, want to contain \"no bytes in\"", cause.Error())
		}
		if strings.Contains(cause.Error(), "no first byte") {
			t.Errorf("cause message = %q, wrongly classified as first-byte stall", cause.Error())
		}
		want := watchdogTestFirstByteBudget + watchdogTestStallBudget
		if elapsed != want {
			t.Errorf("elapsed = %v, want exactly %v (first-byte + stall)", elapsed, want)
		}
	})
}

// TestStartReadWatchdog_ActiveProgress confirms the watchdog does not
// fire while bytes continue to flow, and that it exits cleanly when
// the parent context is cancelled without calling cancelCause.
func TestStartReadWatchdog_ActiveProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Client{}
		ctx, baseCancel := context.WithCancel(context.Background())
		defer baseCancel()
		ctx, cancelCause := context.WithCancelCause(ctx)
		defer cancelCause(nil)

		var cancelCalls atomic.Int32
		wrappedCancel := func(err error) {
			cancelCalls.Add(1)
			cancelCause(err)
		}

		d := digest.Digest{Hash: "abc", SizeBytes: 1_000_000}
		pr := c.startReadWatchdog(ctx, wrappedCancel, nil, d, watchdogTestFirstByteBudget, watchdogTestStallBudget)

		// Drive pr.bytes forward faster than either budget so every
		// watchdog wake observes fresh progress.
		progressCtx, stopProgress := context.WithCancel(context.Background())
		go func() {
			ticker := time.NewTicker(watchdogTestFirstByteBudget / 5)
			defer ticker.Stop()
			for {
				select {
				case <-progressCtx.Done():
					return
				case <-ticker.C:
					pr.bytes.Add(100)
				}
			}
		}()

		// Let several stall-budget intervals pass in virtual time.
		time.Sleep(4 * watchdogTestStallBudget)

		if got := cancelCalls.Load(); got != 0 {
			t.Fatalf("watchdog fired during active progress: cancel calls = %d, cause=%v",
				got, context.Cause(ctx))
		}

		// Cancel everything and verify the watchdog exits via ctx.Done
		// without calling cancelCause. synctest.Wait blocks until the
		// watchdog and progress goroutines both exit.
		stopProgress()
		baseCancel()
		synctest.Wait()
		if got := cancelCalls.Load(); got != 0 {
			t.Fatalf("watchdog called cancelCause after ctx done: %d calls", got)
		}
	})
}

// TestStartReadWatchdog_StatsEvent verifies that when the watchdog
// fires and the StatsHandler implements AddEvent, the
// bytestream_read_watchdog_fired counter is incremented.
func TestStartReadWatchdog_StatsEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &eventStatsHandler{}
		c := &Client{opt: Option{StatsHandler: h}}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)

		d := digest.Digest{Hash: "abc", SizeBytes: 100}
		c.startReadWatchdog(ctx, cancel, nil, d, watchdogTestFirstByteBudget, watchdogTestStallBudget)

		<-ctx.Done()
		// cancelCause fires inside the watchdog goroutine before
		// AddEvent; Wait until the goroutine exits so the counter
		// observation is not racing the watchdog's final instructions.
		synctest.Wait()
		if got := h.count("bytestream_read_watchdog_fired"); got != 1 {
			t.Fatalf("bytestream_read_watchdog_fired = %d, want 1", got)
		}
	})
}
