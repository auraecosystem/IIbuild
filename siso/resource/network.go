// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package resource provides adaptive admission gates. Network is
// sized by AIMD on two gRPC-stats-derived signals: time to first
// byte (latency) and wire-level goodput (NIC throughput).
package resource

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/sync/semaphore"
)

// Network is an adaptive admission gate. The gate is driven by an
// external stats.Handler (see NewStatsHandler) that pushes per-RPC
// TTFB and wire-byte observations into it.
type Network struct {
	name         string
	initial      int
	floor        int
	ceiling      int
	growStep     int
	window       time.Duration
	waitSpanName string
	servSpanName string

	cap      atomic.Int64
	inFlight atomic.Int64

	mu   sync.Mutex
	wake chan struct{}

	reqs        atomic.Int64
	waits       atomic.Int64
	maxInFlight atomic.Int64
	totalBytes  atomic.Int64

	// statMu guards stat, a semaphore.Stat-shaped accumulator of
	// acquire wait and serve durations so the gate reports into the
	// always-on resource-usage table like the static semaphores do.
	statMu sync.Mutex
	stat   semaphore.Stat

	// Per-window accumulators drained by tick.
	windowTTFBHist   windowHist
	windowWireBytes  atomic.Int64
	windowInFlightPk atomic.Int64

	ctrlMu sync.Mutex
	ctrl   controller

	traceWriter atomic.Pointer[writerHolder]

	start  time.Time
	stopCh chan struct{}
	doneCh chan struct{}
}

type writerHolder struct {
	w io.Writer
}

// NewNetwork constructs a Network gate starting at initial and
// starts its controller goroutine. growStep is the additive step
// size applied on each grow decision (AIMD). initial is clamped to
// [floor, ceiling].
func NewNetwork(name string, initial, floor, ceiling, growStep int) *Network {
	g := newNetworkNoStart(name, initial, floor, ceiling, growStep, defaultWindow)
	g.stopCh = make(chan struct{})
	g.doneCh = make(chan struct{})
	go g.run()
	return g
}

// EnableGoodputGainCheck is a no-op; retained as a compatibility stub
// so the env gate in hashfs/fs.go keeps building. Gradient2 doesn't
// need a goodput gain check.
func (g *Network) EnableGoodputGainCheck(on bool) {}

func newNetworkNoStart(name string, initial, floor, ceiling, growStep int, window time.Duration) *Network {
	if floor < 1 {
		floor = 1
	}
	if ceiling < floor {
		ceiling = floor
	}
	if initial < floor {
		initial = floor
	}
	if initial > ceiling {
		initial = ceiling
	}
	if growStep < 1 {
		growStep = 1
	}
	g := &Network{
		name:         fmt.Sprintf("%s/%d..%d", name, floor, ceiling),
		initial:      initial,
		floor:        floor,
		ceiling:      ceiling,
		growStep:     growStep,
		window:       window,
		waitSpanName: fmt.Sprintf("wait:%s", name),
		servSpanName: fmt.Sprintf("serv:%s", name),
		wake:         make(chan struct{}),
		start:        time.Now(),
	}
	g.cap.Store(int64(initial))
	g.ctrl = controller{
		cfg: defaultControllerConfig(initial, floor, ceiling, growStep, window),
	}
	return g
}

// Close stops the controller goroutine. Acquire still works after
// Close; the cap just stops adjusting.
func (g *Network) Close() {
	if g.stopCh == nil {
		return
	}
	select {
	case <-g.stopCh:
		return
	default:
	}
	close(g.stopCh)
	<-g.doneCh
}

// Acquire blocks until a slot is free. The returned release must be
// called when the admitted flush completes (bytes is retained for
// reporting only; the controller does not read it).
func (g *Network) Acquire(ctx context.Context) (context.Context, func(bytes int64, err error), error) {
	_, waitSpan := trace.NewSpan(ctx, g.waitSpanName)
	g.waits.Add(1)
	defer waitSpan.Close(nil)
	defer g.waits.Add(-1)

	start := time.Now()

	for {
		inf := g.inFlight.Load()
		curCap := g.cap.Load()
		if inf < curCap {
			if !g.inFlight.CompareAndSwap(inf, inf+1) {
				continue
			}
			g.reqs.Add(1)
			newInFlight := inf + 1
			for {
				m := g.maxInFlight.Load()
				if newInFlight <= m || g.maxInFlight.CompareAndSwap(m, newInFlight) {
					break
				}
			}
			for {
				p := g.windowInFlightPk.Load()
				if newInFlight <= p || g.windowInFlightPk.CompareAndSwap(p, newInFlight) {
					break
				}
			}
			servCtx, servSpan := trace.NewSpan(ctx, g.servSpanName)
			waitDur := time.Since(start)
			if waitDur > 1*time.Second {
				clog.Infof(ctx, "wait %s for %s", g.name, waitDur)
			}
			grantedAt := time.Now()
			return servCtx, func(bytes int64, err error) {
				st, ok := status.FromError(err)
				if !ok {
					st = status.FromContextError(err)
				}
				servSpan.Close(st.Proto())
				if bytes > 0 {
					g.totalBytes.Add(bytes)
				}
				g.statMu.Lock()
				g.stat.Update(waitDur, time.Since(grantedAt), err != nil)
				g.statMu.Unlock()
				g.release()
			}, nil
		}

		g.mu.Lock()
		wake := g.wake
		g.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx, func(int64, error) {}, context.Cause(ctx)
		}
	}
}

func (g *Network) release() {
	g.inFlight.Add(-1)
	g.broadcastWake()
}

func (g *Network) broadcastWake() {
	g.mu.Lock()
	close(g.wake)
	g.wake = make(chan struct{})
	g.mu.Unlock()
}

// observeTTFB is called by the stats handler for each download RPC
// with the time from Begin to first InPayload.
func (g *Network) observeTTFB(d time.Duration) {
	g.windowTTFBHist.observe(d)
}

// observeWireBytes is called by the stats handler for each InPayload
// with the wire-level byte count. Summed per window for the goodput
// signal.
func (g *Network) observeWireBytes(n int64) {
	if n <= 0 {
		return
	}
	g.windowWireBytes.Add(n)
}

// setCap clamps to [floor, ceiling]. A grow wakes blocked acquirers;
// a shrink lets them drain naturally.
func (g *Network) setCap(n int) {
	target := int64(n)
	if target < int64(g.floor) {
		target = int64(g.floor)
	}
	if target > int64(g.ceiling) {
		target = int64(g.ceiling)
	}
	old := g.cap.Swap(target)
	if target > old {
		g.broadcastWake()
	}
}

// SetTraceWriter installs an io.Writer that receives one CSV row per
// controller tick. Columns: ms,phase,N,in_flight_peak,ttfb_ms,
// baseline_ms,goodput_mbps,samples,decision. Caller writes the
// header; pass nil to stop writing.
func (g *Network) SetTraceWriter(w io.Writer) {
	if w == nil {
		g.traceWriter.Store(nil)
		return
	}
	g.traceWriter.Store(&writerHolder{w: w})
}

func (g *Network) Name() string     { return g.name }
func (g *Network) Capacity() int    { return int(g.cap.Load()) }
func (g *Network) NumServs() int    { return int(g.inFlight.Load()) }
func (g *Network) NumWaits() int    { return int(g.waits.Load()) }
func (g *Network) NumRequests() int { return int(g.reqs.Load()) }

// Stat returns the acquire wait / serve duration accumulator in the
// shape the resource-usage table consumes, so the adaptive gate
// reports there alongside the static semaphores.
func (g *Network) Stat() semaphore.Stat {
	g.statMu.Lock()
	defer g.statMu.Unlock()
	s := g.stat
	s.Name = g.name
	return s
}

func (g *Network) Floor() int         { return g.floor }
func (g *Network) Ceiling() int       { return g.ceiling }
func (g *Network) MaxInFlight() int64 { return g.maxInFlight.Load() }
func (g *Network) TotalBytes() int64  { return g.totalBytes.Load() }

func (g *Network) run() {
	defer close(g.doneCh)
	ticker := time.NewTicker(g.window)
	defer ticker.Stop()
	for {
		select {
		case <-g.stopCh:
			return
		case now := <-ticker.C:
			g.tick(now)
		}
	}
}

type tickSnapshotResult struct {
	ttfbMean      time.Duration
	ttfbMedian    time.Duration
	ttfbP25       time.Duration
	ttfbP25Quorum int64
	ttfbSamples   int64
	peakInFlight  int64
	goodputBps    float64
}

func (g *Network) tickSnapshot() tickSnapshotResult {
	count, mean, median, p25, p25Count := g.windowTTFBHist.snapshotAndReset()
	wb := g.windowWireBytes.Swap(0)
	peak := g.windowInFlightPk.Swap(0)
	cur := g.inFlight.Load()
	if cur > peak {
		peak = cur
	}
	return tickSnapshotResult{
		ttfbMean:      mean,
		ttfbMedian:    median,
		ttfbP25:       p25,
		ttfbP25Quorum: p25Count,
		ttfbSamples:   count,
		peakInFlight:  peak,
		goodputBps:    float64(wb) / g.window.Seconds(),
	}
}

func (g *Network) tick(now time.Time) {
	s := g.tickSnapshot()
	curCap := int(g.cap.Load())

	g.ctrlMu.Lock()
	newCap, decision, ph := g.ctrl.advance(s.ttfbMedian, s.ttfbP25, s.ttfbSamples, s.ttfbP25Quorum, s.peakInFlight, s.goodputBps, curCap)
	baseline := g.ctrl.baseline()
	gpEWMA := g.ctrl.goodputEWMA
	g.ctrlMu.Unlock()

	if newCap != curCap {
		g.setCap(newCap)
	}

	if wh := g.traceWriter.Load(); wh != nil && wh.w != nil {
		ms := time.Since(g.start).Milliseconds()
		fmt.Fprintf(wh.w, "%d,%s,%d,%d,%.1f,%.1f,%.1f,%.1f,%.1f,%d,%d,%s\n",
			ms, ph.String(), newCap, s.peakInFlight,
			float64(s.ttfbMedian)/float64(time.Millisecond),
			float64(s.ttfbP25)/float64(time.Millisecond),
			float64(baseline)/float64(time.Millisecond),
			s.goodputBps/(1024*1024),
			gpEWMA/(1024*1024),
			s.ttfbSamples, s.ttfbP25Quorum, decision)
	}
}

// Dump writes a human-readable summary.
func (g *Network) Dump(w io.Writer) {
	g.ctrlMu.Lock()
	loaded := g.ctrl.loadedWindows
	idle := g.ctrl.idleWindows
	grows := g.ctrl.grows
	shrinks := g.ctrl.shrinks
	holds := g.ctrl.holds
	updates := g.ctrl.updates
	appLimited := g.ctrl.appLimited
	longRtt := g.ctrl.baseline()
	lastSample := g.ctrl.lastSampleRtt
	estimated := int(g.ctrl.estimatedLimit)
	g.ctrlMu.Unlock()

	finalN := g.Capacity()
	fmt.Fprintf(w, "\nresource.Network %q (Gradient2):\n", g.name)
	fmt.Fprintf(w, "  final N=%d estimated=%d initial=%d floor=%d ceiling=%d\n",
		finalN, estimated, g.initial, g.floor, g.ceiling)
	fmt.Fprintf(w, "  windows: loaded=%d idle=%d total=%d\n", loaded, idle, loaded+idle)
	fmt.Fprintf(w, "  updates: total=%d app_limited=%d grows=%d shrinks=%d holds=%d\n",
		updates, appLimited, grows, shrinks, holds)
	fmt.Fprintf(w, "  peak in-flight: %d\n", g.maxInFlight.Load())
	fmt.Fprintf(w, "  total bytes admitted: %s\n", formatMB(g.totalBytes.Load()))
	fmt.Fprintf(w, "  longRtt EWMA: %s\n", longRtt.Round(time.Millisecond))
	fmt.Fprintf(w, "  last sample RTT: %s\n", lastSample.Round(time.Millisecond))
}

func formatMB(bytes int64) string {
	return fmt.Sprintf("%.1f MB", float64(bytes)/(1024*1024))
}
