// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"testing"
	"time"

	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/ui"
)

// TestProgress_DoneMiddleStepLeaksInActives demonstrates that update() only
// pops done steps from the head of p.actives. If a step in the middle finishes
// while an older step is still running, the done step stays in the heap until
// the older step also finishes. A correct implementation would remove any done
// step, not just the head.
func TestProgress_DoneMiddleStepLeaksInActives(t *testing.T) {
	currentUI := ui.Default
	defer func() { ui.Default = currentUI }()
	ui.Default = &ui.LogUI{}

	var p progress
	b := &Builder{
		statusReporter: noopStatusReporter{},
		plan:           &plan{},
		stats:          &stats{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	now := time.Now()
	mkStep := func(desc string, start time.Time) *Step {
		s := &Step{
			cmd:       &execute.Cmd{Desc: desc},
			state:     &stepState{},
			startTime: start,
		}
		s.setPhase(stepStart)
		return s
	}
	s0 := mkStep("head", now.Add(-3*time.Second))
	s1 := mkStep("middle", now.Add(-2*time.Second))
	s2 := mkStep("tail", now.Add(-1*time.Second))

	p.start(ctx, b)
	t.Cleanup(p.stop)

	p.step(b, s0, progressPrefixStart+s0.cmd.Desc)
	p.step(b, s1, progressPrefixStart+s1.cmd.Desc)
	p.step(b, s2, progressPrefixStart+s2.cmd.Desc)

	// Finish only the middle step; s0 (head) keeps running.
	s1.setPhase(stepDone)

	// Allow several ticks of update (ticker is 100ms).
	time.Sleep(500 * time.Millisecond)

	p.mu.Lock()
	n := len(p.actives)
	p.mu.Unlock()

	if want := 2; n != want {
		t.Errorf("len(p.actives)=%d after middle step finished; want %d (bug: done non-head steps leak in the heap)", n, want)
	}
}

// TestProgress_WeightedDurationSkewedByDoneMiddleStep demonstrates that
// update() divides the elapsed duration across len(p.actives), which includes
// done-but-not-popped entries. addWeightedDuration silently drops the share
// meant for done steps, so the total weight added to live steps is less than
// wall time.
func TestProgress_WeightedDurationSkewedByDoneMiddleStep(t *testing.T) {
	currentUI := ui.Default
	defer func() { ui.Default = currentUI }()
	ui.Default = &ui.LogUI{}

	var p progress
	b := &Builder{
		statusReporter: noopStatusReporter{},
		plan:           &plan{},
		stats:          &stats{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	now := time.Now()
	mkStep := func(desc string, start time.Time) *Step {
		s := &Step{
			cmd:       &execute.Cmd{Desc: desc},
			state:     &stepState{},
			startTime: start,
		}
		s.setPhase(stepStart)
		return s
	}
	s0 := mkStep("head", now.Add(-3*time.Second))
	s1 := mkStep("middle", now.Add(-2*time.Second))
	s2 := mkStep("tail", now.Add(-1*time.Second))

	p.start(ctx, b)
	t.Cleanup(p.stop)

	p.step(b, s0, progressPrefixStart+s0.cmd.Desc)
	p.step(b, s1, progressPrefixStart+s1.cmd.Desc)
	p.step(b, s2, progressPrefixStart+s2.cmd.Desc)
	s1.setPhase(stepDone)

	// Take a baseline to ignore weight accumulated during setup.
	baseline := s0.getWeightedDuration() + s2.getWeightedDuration()

	window := 1 * time.Second
	start := time.Now()
	time.Sleep(window)
	elapsed := time.Since(start)

	added := s0.getWeightedDuration() + s2.getWeightedDuration() - baseline

	// Correct behavior: s1 is popped, wd = elapsed/2 per tick distributed to
	// s0 and s2, so added ~= elapsed. Buggy behavior: s1 lingers, wd =
	// elapsed/3 per tick distributed to s0, s1, s2 but s1 rejects, so added
	// ~= 2*elapsed/3.
	threshold := time.Duration(float64(elapsed) * 0.9)
	if added < threshold {
		t.Errorf("weight added to live steps=%v over elapsed=%v; want >= %v (bug: done middle step absorbs weight that is then dropped)", added, elapsed, threshold)
	}
}

func TestProgress_NotIsTerminal(t *testing.T) {
	currentUI := ui.Default
	defer func() { ui.Default = currentUI }()
	ui.Default = &ui.LogUI{}
	var p progress
	b := &Builder{
		statusReporter: noopStatusReporter{},
		plan:           &plan{},
		stats:          &stats{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.start(ctx, b)

	step := &Step{
		cmd: &execute.Cmd{
			Desc: "ACTION sample",
		},
		state: &stepState{},
	}
	step.setPhase(stepStart)
	p.step(b, step, progressPrefixStart)
	started := time.Now()
	var count int64
	for count == 0 && time.Since(started) < 1*time.Second {
		time.Sleep(200 * time.Millisecond)
		count = p.count.Load()
		t.Logf("count=%d", count)
	}
	if count == 0 {
		t.Errorf("progress count=%d; want >0", count)
	}
	step.setPhase(stepDone)
	p.step(b, step, progressPrefixFinish)
	p.stop()

	if w := step.getWeightedDuration(); w == 0 {
		t.Errorf("weighted_duration=0; want non-zero")
	}
}
