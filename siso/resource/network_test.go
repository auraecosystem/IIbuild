// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resource

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNetwork_AcquireReleaseBasic(t *testing.T) {
	g := newNetworkNoStart("test", 4, 2, 8, 1, 1*time.Second)
	ctx := context.Background()

	_, rel1, err := g.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	_, rel2, err := g.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	if got := g.NumServs(); got != 2 {
		t.Errorf("NumServs: got %d want 2", got)
	}

	rel1(1<<20, nil)
	rel2(2<<20, nil)

	if got := g.NumServs(); got != 0 {
		t.Errorf("NumServs after release: got %d want 0", got)
	}
	if got := g.TotalBytes(); got != 3<<20 {
		t.Errorf("TotalBytes: got %d want %d", got, 3<<20)
	}
}

func TestNetwork_StatAccumulates(t *testing.T) {
	g := newNetworkNoStart("flush", 4, 2, 8, 1, 1*time.Second)
	ctx := context.Background()

	_, rel1, err := g.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	rel1(1<<20, nil)
	_, rel2, err := g.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	rel2(0, errors.New("boom"))

	s := g.Stat()
	if s.Name != g.Name() {
		t.Errorf("Stat().Name = %q, want %q (g.Name())", s.Name, g.Name())
	}
	if s.N != 2 {
		t.Errorf("Stat().N = %d, want 2", s.N)
	}
	if s.NErr != 1 {
		t.Errorf("Stat().NErr = %d, want 1 (one release reported an error)", s.NErr)
	}
}

func TestNetwork_AcquireBlocksAtCap(t *testing.T) {
	g := newNetworkNoStart("test", 1, 1, 1, 1, 1*time.Second)
	ctx := context.Background()

	_, rel, err := g.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	ch := make(chan error, 1)
	go func() {
		_, rel2, err := g.Acquire(ctx)
		if err == nil {
			rel2(0, nil)
		}
		ch <- err
	}()

	select {
	case <-ch:
		t.Fatal("second Acquire did not block at cap=1")
	case <-time.After(50 * time.Millisecond):
	}

	rel(0, nil)

	select {
	case err := <-ch:
		if err != nil {
			t.Fatalf("blocked acquire returned error: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("blocked acquire did not wake after release")
	}
}

func TestNetwork_AcquireRespectsCancel(t *testing.T) {
	g := newNetworkNoStart("test", 1, 1, 1, 1, 1*time.Second)
	ctx, cancel := context.WithCancel(context.Background())

	_, rel, err := g.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer rel(0, nil)

	done := make(chan error, 1)
	go func() {
		_, _, err := g.Acquire(ctx)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancel error, got nil")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err: got %v want context.Canceled", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("blocked acquire did not return after cancel")
	}
}

func TestNetwork_ObserveTTFBAndWireBytes(t *testing.T) {
	g := newNetworkNoStart("test", 16, 4, 16, 16, 1*time.Second)
	g.observeTTFB(50 * time.Millisecond)
	g.observeTTFB(100 * time.Millisecond)
	g.observeWireBytes(1 << 20)
	g.observeWireBytes(2 << 20)

	count, _, median, _, _ := g.windowTTFBHist.snapshotAndReset()
	if count != 2 {
		t.Errorf("ttfb count: got %d want 2", count)
	}
	if median == 0 {
		t.Errorf("median should be nonzero after observations")
	}
	if got := g.windowWireBytes.Load(); got != 3<<20 {
		t.Errorf("windowWireBytes: got %d want %d", got, 3<<20)
	}
}

func TestNetwork_TickGrowsUnderHealthyLoad(t *testing.T) {
	g := newNetworkNoStart("test", 128, 16, 2048, 16, 1*time.Second)
	// Run enough healthy ticks to accumulate a meaningful grow with
	// the Gradient2 + smoothing + queueSize update rule.
	prev := g.Capacity()
	for i := 0; i < 20; i++ {
		for j := 0; j < 100; j++ {
			g.observeTTFB(100 * time.Millisecond)
		}
		g.windowInFlightPk.Store(int64(g.Capacity()))
		g.tick(time.Unix(int64(i), 0))
	}
	if g.Capacity() <= prev {
		t.Fatalf("cap did not grow under healthy load: %d -> %d", prev, g.Capacity())
	}
}

func TestNetwork_TickShrinksOnInflation(t *testing.T) {
	g := newNetworkNoStart("test", 128, 16, 2048, 16, 1*time.Second)
	// Seed longRtt baseline with 15 samples at 100ms.
	for i := 0; i < 15; i++ {
		g.ctrl.pushBaseline(100 * time.Millisecond)
	}
	prev := g.Capacity()
	// Inflated tick: p50 = 400ms (4× baseline).
	for j := 0; j < 100; j++ {
		g.observeTTFB(400 * time.Millisecond)
	}
	g.windowInFlightPk.Store(int64(g.Capacity()))
	g.tick(time.Unix(10, 0))
	if g.Capacity() >= prev {
		t.Fatalf("cap did not shrink: prev=%d new=%d", prev, g.Capacity())
	}
}

func TestNetwork_TraceCSVFormat(t *testing.T) {
	g := newNetworkNoStart("flush", 128, 16, 2048, 16, 1*time.Second)
	var buf bytes.Buffer
	g.SetTraceWriter(&buf)

	for j := 0; j < 100; j++ {
		g.observeTTFB(50 * time.Millisecond)
	}
	g.windowWireBytes.Store(10 << 20)
	g.windowInFlightPk.Store(128)
	g.tick(time.Unix(0, 0))

	fields := strings.Split(strings.TrimSpace(buf.String()), ",")
	// ms,phase,N,in_flight_peak,ttfb_p50,ttfb_p25,baseline,goodput,goodput_ewma,samples,p25_bucket,decision
	if len(fields) != 12 {
		t.Fatalf("expected 12 fields, got %d: %q", len(fields), buf.String())
	}
	if fields[1] != "active" {
		t.Errorf("phase: got %q want active", fields[1])
	}
}

func TestNetwork_ControllerGoroutineStopsOnClose(t *testing.T) {
	g := NewNetwork("test", 2, 2, 4, 1)
	time.Sleep(10 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		g.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not return")
	}
}

func TestNetwork_LiveSmoke(t *testing.T) {
	g := NewNetwork("smoke", 4, 2, 16, 1)
	defer g.Close()

	ctx := context.Background()
	var wg sync.WaitGroup
	var admitted atomic.Int64
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, rel, err := g.Acquire(ctx)
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			admitted.Add(1)
			rel(1<<20, nil)
		}()
	}
	wg.Wait()

	if admitted.Load() != 50 {
		t.Errorf("admitted: got %d want 50", admitted.Load())
	}
	if g.TotalBytes() != 50<<20 {
		t.Errorf("TotalBytes: got %d want %d", g.TotalBytes(), 50<<20)
	}
}
