// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resource

import (
	"testing"
	"time"
)

func newCtrl(initial, floor, ceiling, _ int) *controller {
	c := &controller{
		cfg: defaultControllerConfig(initial, floor, ceiling, 0, 1*time.Second),
	}
	c.estimatedLimit = float64(initial)
	c.longRtt = newEWMA(c.cfg.longRttWindow, c.cfg.longRttWarmup)
	return c
}

// feed pushes n RTT samples into longRtt so the EWMA has a stable
// baseline when tests exercise grow/shrink.
func feed(c *controller, rtt time.Duration, n int) {
	for i := 0; i < n; i++ {
		c.longRtt.add(float64(rtt))
	}
}

// step is a convenience: passes same TTFB for mean/median/p25 (all
// currently use sampleRtt=first arg), sufficient samples, and a
// peakInFlight ≥ currentLimit/2 so the app-limited guard doesn't fire.
func step(c *controller, rtt time.Duration, samples, peak int64, _ float64, curCap int) (int, string, phase) {
	return c.advance(rtt, rtt, samples, samples, peak, 0, curCap)
}

func TestEWMA_WarmupIsPlainAverage(t *testing.T) {
	e := newEWMA(600, 5)
	vals := []float64{100, 200, 300, 400, 500}
	for _, v := range vals {
		e.add(v)
	}
	// After 5 warmup samples: simple mean = 300.
	if e.value != 300 {
		t.Fatalf("ewma warmup mean: got %v want 300", e.value)
	}
}

func TestEWMA_PostWarmupUsesFactor(t *testing.T) {
	e := newEWMA(100, 2) // small window for quick convergence in test
	e.add(100)
	e.add(100)
	// EWMA now = 100. Factor = 2/(100+1) ~= 0.0198.
	// Add a 200 sample: value = 100*(1-0.0198) + 200*0.0198 ~= 101.98.
	e.add(200)
	if e.value < 101 || e.value > 103 {
		t.Fatalf("ewma post-warmup: got %v want ~102", e.value)
	}
}

func TestGradient2_InitialTickSeedsFromCurCap(t *testing.T) {
	c := &controller{
		cfg: defaultControllerConfig(128, 16, 4096, 0, 1*time.Second),
	}
	// No prior estimated limit; seeding should happen on first tick.
	step(c, 150*time.Millisecond, 100, 128, 0, 128)
	if c.estimatedLimit == 0 {
		t.Fatal("estimatedLimit not seeded on first tick")
	}
}

func TestGradient2_SkipUnloadedBelowSampleFloor(t *testing.T) {
	c := newCtrl(128, 16, 4096, 0)
	newCap, decision, _ := step(c, 150*time.Millisecond, 5, 128, 0, 128)
	if decision != "skip_unloaded" {
		t.Fatalf("decision: got %q want skip_unloaded", decision)
	}
	if newCap != 128 {
		t.Fatalf("cap should not change on skip: got %d", newCap)
	}
}

func TestGradient2_AppLimitedHolds(t *testing.T) {
	c := newCtrl(128, 16, 4096, 0)
	feed(c, 150*time.Millisecond, 15)
	// peak=10 (below limit/2 = 64) → app_limited.
	newCap, decision, _ := step(c, 150*time.Millisecond, 100, 10, 0, 128)
	if decision != "app_limited" {
		t.Fatalf("decision: got %q want app_limited", decision)
	}
	if newCap != 128 {
		t.Fatalf("cap should not change when app-limited: got %d", newCap)
	}
}

func TestGradient2_HealthyTickGrows(t *testing.T) {
	c := newCtrl(128, 16, 4096, 0)
	feed(c, 150*time.Millisecond, 15)
	// sample = longRtt: gradient = tolerance*1.0 clamp 1.0 = 1.0.
	// newLimit = 128*1.0 + queueSize(16) = 144. Smoothed at s=0.5:
	// 128*0.5 + 144*0.5 = 136. Growth is ~8/tick at this scale.
	cap := 128
	for i := 0; i < 20; i++ {
		newCap, _, _ := step(c, 150*time.Millisecond, 100, int64(cap), 0, cap)
		cap = newCap
	}
	if cap <= 128 {
		t.Fatalf("cap did not grow across 20 healthy ticks: got %d", cap)
	}
}

func TestGradient2_InflatedSampleShrinks(t *testing.T) {
	c := newCtrl(128, 16, 4096, 0)
	feed(c, 100*time.Millisecond, 15)
	// sample = 300ms (3× longRtt). gradient = 1.5*100/300 = 0.5.
	// newLimit = 128*0.5 + 16 = 80. Smoothed at s=0.5:
	// 128*0.5 + 80*0.5 = 104.
	newCap, decision, _ := step(c, 300*time.Millisecond, 100, 128, 0, 128)
	if decision != "shrink" {
		t.Fatalf("decision: got %q want shrink", decision)
	}
	if newCap >= 128 {
		t.Fatalf("cap did not shrink: got %d", newCap)
	}
}

func TestGradient2_GradientClampedAt0_5(t *testing.T) {
	c := newCtrl(128, 16, 4096, 0)
	feed(c, 50*time.Millisecond, 15)
	// sample = 1000ms (20× longRtt). Raw gradient = 1.5*50/1000 = 0.075.
	// Clamped to 0.5. newLimit = 128*0.5 + 16 = 80. Smoothed at s=0.5:
	// 128*0.5 + 80*0.5 = 104. Not a 90% drop, only ~20%.
	newCap, _, _ := step(c, 1*time.Second, 100, 128, 0, 128)
	if newCap < 90 {
		t.Fatalf("shrink below 0.5x floor: got %d want ~104", newCap)
	}
}

func TestGradient2_RecoveryDecayTriggers(t *testing.T) {
	c := newCtrl(128, 16, 4096, 0)
	feed(c, 500*time.Millisecond, 15) // longRtt starts high
	before := c.longRtt.value
	// Fast sample: longRtt/sample = 500/100 = 5 > 2, trigger decay.
	step(c, 100*time.Millisecond, 100, 128, 0, 128)
	after := c.longRtt.value
	if after >= before {
		t.Fatalf("longRtt did not decay on recovery: before=%v after=%v", before, after)
	}
}

func TestGradient2_CapClampsAtFloor(t *testing.T) {
	c := newCtrl(64, 32, 4096, 0)
	feed(c, 50*time.Millisecond, 15)
	cap := 64
	// Hammer with 500ms (10× longRtt) until cap bottoms out.
	for i := 0; i < 50; i++ {
		newCap, _, _ := step(c, 500*time.Millisecond, 100, int64(cap), 0, cap)
		cap = newCap
	}
	if cap < 32 {
		t.Fatalf("cap went below floor: got %d want >= 32", cap)
	}
}

func TestGradient2_CapClampsAtCeiling(t *testing.T) {
	c := newCtrl(128, 16, 200, 0)
	feed(c, 150*time.Millisecond, 15)
	cap := 128
	for i := 0; i < 50; i++ {
		newCap, _, _ := step(c, 150*time.Millisecond, 100, int64(cap), 0, cap)
		cap = newCap
	}
	if cap > 200 {
		t.Fatalf("cap went above ceiling: got %d want <= 200", cap)
	}
}

func TestGradient2_BaselineReturnsLongRtt(t *testing.T) {
	c := newCtrl(128, 16, 4096, 0)
	feed(c, 200*time.Millisecond, 15)
	// baseline should reflect longRtt value.
	if diff := c.baseline() - 200*time.Millisecond; diff > time.Millisecond || diff < -time.Millisecond {
		t.Fatalf("baseline: got %v want ~200ms", c.baseline())
	}
}
