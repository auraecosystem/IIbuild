// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resource

import "time"

// Gradient2 admission controller, adapted from Netflix's
// concurrency-limits library (Gradient2Limit.java): the same control
// law, re-driven on windowed p50 TTFB samples with build-shaped
// constants (see smoothing and queueSizeFor). It is a production-tested
// alternative to min-RTT-based algorithms for heterogeneous RPC
// workloads, which is exactly our situation (blob sizes span 5
// orders of magnitude, per-window RTT is bursty).
//
// The algorithm tracks a long-window exponentially smoothed average
// of per-window RTT samples. Every update, it computes
//
//	gradient = clamp(tolerance * longRtt / sampleRtt, 0.5, 1.0)
//	newLimit = currentLimit * gradient + queueSize
//	newLimit = currentLimit * (1 - smoothing) + newLimit * smoothing
//
// Three properties to note:
//
//  1. No minRTT, no probing: the long-window EWMA naturally stays
//     fresh without periodic resets.
//  2. Gradient is floored at 0.5, so the loop can never shrink by
//     more than 50% in one update.
//  3. queueSize is a fixed (or limit-scaled) headroom that keeps the
//     limit growing past the pure-gradient fixed point, so the
//     controller probes upward as long as latency is healthy.

type phase int // kept for trace compatibility

const (
	phaseActive phase = iota // Gradient2 has no phases; always "active"
	numPhases
)

func (p phase) String() string { return "active" }

const (
	defaultWindow = 1 * time.Second

	// Long-window EWMA parameters. 600 samples at 1s cadence is 10
	// minutes of decay memory, matching Netflix's default. Warmup
	// window runs a simple average for the first 10 samples before
	// switching to EWMA.
	longRttWindow = 600
	longRttWarmup = 10

	// tolerance: how much longRtt / sampleRtt deviation is still
	// treated as "healthy" (gradient=1.0). Default 1.5.
	tolerance = 1.5

	// smoothing: blend factor for the new limit into the current.
	// Netflix's default is 0.2, tuned for a 10-minute EWMA horizon
	// on always-on services. For a 2-minute build we want faster
	// grow/shrink; 0.5 gives ~2.5x faster convergence in both
	// directions while still damping per-window noise.
	smoothing = 0.5

	// recoveryFactor: when longRtt/sampleRtt > 2 (we've recovered
	// from a slow period) decay longRtt by this factor each tick so
	// the EWMA catches down faster.
	recoveryDecayFactor  = 0.95
	recoveryTriggerRatio = 2.0

	// minSamplesPerWindow: filter out windows with too few RPCs for
	// the per-window mean to be meaningful.
	minSamplesPerWindow = 10

	// minSampleRtt: treat sub-threshold RTTs as effectively zero
	// (cache hits, no-op paths). Skip the update.
	minSampleRtt = 5 * time.Millisecond
)

// queueSizeFor returns the additive headroom (in RPCs) used in the
// Gradient2 update. Netflix's default is a constant 4 which is sized
// for their typical server-side limits in the hundreds. With our
// smoothing (0.5) baked in, effective growth per healthy tick is
// `0.5 * queueSize`. At our target scale (N ~ 4000 on 2.5 GbE)
// constant-4 converges in minutes, longer than our whole build.
//
// limit/4 gives growth of `0.125*limit` per tick, doubling time ~6
// ticks regardless of scale. This was empirically the smallest
// queueSize that lets the cap reach steady-state inside the first
// 30s of a 2-minute build, removing the "ramp tax" of starting from
// `runtimex.NumCPU()*8` (siso historical default). limit/8 leaves
// the cap stuck at half its operating point for ~half the build.
//
// Trade-off: the equilibrium gradient (where shrink stops being net
// positive) is `1 - 1/k` for queueSize=limit/k, so `limit/4` shifts
// equilibrium from 0.875 to 0.75 -- the controller is less reactive
// to mild inflation (sample needs to be 2.0x baseline to start
// shrinking instead of 1.71x). On a stationary network this is
// fine; on a shrinking-bandwidth scenario the slower shrink-rate
// might cause overshoot.
func queueSizeFor(limit int) int {
	q := limit / 4
	if q < 4 {
		q = 4
	}
	return q
}

type controllerConfig struct {
	window        time.Duration
	initial       int
	floor         int
	ceiling       int
	longRttWindow int
	longRttWarmup int
	tolerance     float64
	smoothing     float64
}

func defaultControllerConfig(initial, floor, ceiling, _ int, window time.Duration) controllerConfig {
	return controllerConfig{
		window:        window,
		initial:       initial,
		floor:         floor,
		ceiling:       ceiling,
		longRttWindow: longRttWindow,
		longRttWarmup: longRttWarmup,
		tolerance:     tolerance,
		smoothing:     smoothing,
	}
}

// ewma is Netflix's ExpAvgMeasurement: a simple average during
// warmup, then an EWMA with factor = 2 / (window + 1).
type ewma struct {
	value  float64
	sum    float64
	count  int
	window int
	warmup int
}

func newEWMA(window, warmup int) ewma {
	return ewma{window: window, warmup: warmup}
}

func (e *ewma) add(sample float64) float64 {
	if e.count < e.warmup {
		e.count++
		e.sum += sample
		e.value = e.sum / float64(e.count)
	} else {
		factor := 2.0 / float64(e.window+1)
		e.value = e.value*(1-factor) + sample*factor
	}
	return e.value
}

// decay multiplies the current value, used for the recovery speedup.
func (e *ewma) decay(factor float64) {
	e.value *= factor
}

type controller struct {
	cfg controllerConfig

	phase phase // always active; kept for trace compatibility

	// estimatedLimit is the cap the algorithm wants. Network.setCap
	// clamps and publishes. Stored as float for smoothing precision.
	estimatedLimit float64

	// longRtt tracks a long-window EWMA of per-window sample RTTs.
	longRtt ewma

	// Last observed sample, for Dump.
	lastSampleRtt time.Duration

	// Statistics for Dump.
	updates       int
	appLimited    int
	grows         int
	shrinks       int
	holds         int
	phaseTime     [numPhases]time.Duration
	loadedWindows int
	idleWindows   int

	// Fields below are retained for trace compatibility and are no
	// longer used by the control logic. They exist so the CSV writer
	// and Dump formatter keep working without restructuring.
	baselineLen, baselinePos int
	baselineRing             []time.Duration
	goodputEWMA              float64
}

// advance handles one control tick.
//
// sampleRtt is the per-window aggregate used by the algorithm
// (Netflix uses window-average; we pass p50 which behaves similarly
// for non-heavy-tail distributions). peakInFlight is the max
// in-flight observed during the window.
func (c *controller) advance(sampleRtt time.Duration, _ time.Duration, ttfbSamples, _ int64, peakInFlight int64, goodputBps float64, curCap int) (int, string, phase) {
	c.phaseTime[c.phase] += c.cfg.window

	if c.estimatedLimit == 0 {
		// First tick: seed from curCap (which is the gate's current cap).
		c.estimatedLimit = float64(curCap)
		if c.longRtt.window == 0 {
			c.longRtt = newEWMA(c.cfg.longRttWindow, c.cfg.longRttWarmup)
		}
	}

	if ttfbSamples < minSamplesPerWindow || sampleRtt < minSampleRtt {
		c.idleWindows++
		return curCap, "skip_unloaded", c.phase
	}
	c.loadedWindows++
	c.updates++
	c.lastSampleRtt = sampleRtt

	short := float64(sampleRtt)
	long := c.longRtt.add(short)

	// Recovery speedup: if longRtt is much higher than a fast sample,
	// we're emerging from a loaded period. Let the EWMA catch down
	// faster so the gradient doesn't stay stuck at 1.0 for too long.
	if long/short > recoveryTriggerRatio {
		c.longRtt.decay(recoveryDecayFactor)
		long = c.longRtt.value
	}

	// App-limited: the gate isn't binding, so we don't have a
	// meaningful gradient sample. Hold.
	if peakInFlight*2 < int64(c.estimatedLimit) {
		c.appLimited++
		c.holds++
		return curCap, "app_limited", c.phase
	}

	// Gradient: bounded to [0.5, 1.0]. Above 1 means long >>
	// sample (we're actually under-loaded), treat as 1. Below 0.5
	// means a severe spike, clamp to avoid aggressive shedding.
	gradient := c.cfg.tolerance * long / short
	if gradient > 1.0 {
		gradient = 1.0
	}
	if gradient < 0.5 {
		gradient = 0.5
	}

	queueSize := float64(queueSizeFor(int(c.estimatedLimit)))
	newLimit := c.estimatedLimit*gradient + queueSize
	// Smoothing: blend new with current.
	newLimit = c.estimatedLimit*(1-c.cfg.smoothing) + newLimit*c.cfg.smoothing

	if newLimit < float64(c.cfg.floor) {
		newLimit = float64(c.cfg.floor)
	}
	if newLimit > float64(c.cfg.ceiling) {
		newLimit = float64(c.cfg.ceiling)
	}

	decision := "hold"
	switch {
	case int(newLimit) > curCap:
		c.grows++
		decision = "grow"
	case int(newLimit) < curCap:
		c.shrinks++
		decision = "shrink"
	default:
		c.holds++
	}
	c.estimatedLimit = newLimit
	return int(newLimit), decision, c.phase
}

// baseline returns the current longRtt, for trace CSV compatibility.
func (c *controller) baseline() time.Duration {
	return time.Duration(c.longRtt.value)
}

// pushBaseline is retained for test compatibility; Gradient2 doesn't
// use an external baseline ring, so this just seeds the longRtt EWMA.
func (c *controller) pushBaseline(d time.Duration) {
	if c.longRtt.window == 0 {
		c.longRtt = newEWMA(c.cfg.longRttWindow, c.cfg.longRttWarmup)
	}
	c.longRtt.add(float64(d))
	c.baselineLen++
	if c.baselineLen > c.cfg.longRttWindow {
		c.baselineLen = c.cfg.longRttWindow
	}
}
