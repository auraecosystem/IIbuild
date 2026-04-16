// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"testing"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"go.chromium.org/build/siso/execute"
)

func TestStepMetricsDone_NoExecutionMetadata(t *testing.T) {
	ctx := t.Context()
	step := &Step{
		state: &stepState{},
		cmd:   &execute.Cmd{},
	}
	var m StepMetric
	m.done(ctx, step, time.Now())
	t.Logf("m.done passed without panic")
}

func TestStepMetricsDone_LocalExecution(t *testing.T) {
	ctx := t.Context()

	const execDuration = 2 * time.Second
	const queueDuration = 5 * time.Second
	endTime := time.Now()
	startTime := endTime.Add(-execDuration)
	queuedTime := startTime.Add(-queueDuration)
	buildStart := startTime.Add(-10 * time.Second)

	result := &rpb.ActionResult{
		ExecutionMetadata: &rpb.ExecutedActionMetadata{
			QueuedTimestamp:             timestamppb.New(queuedTime),
			ExecutionStartTimestamp:     timestamppb.New(startTime),
			ExecutionCompletedTimestamp: timestamppb.New(endTime),
		},
	}

	step := &Step{
		state: &stepState{},
		cmd:   &execute.Cmd{},
	}
	step.cmd.SetActionResult(result, false)

	var m StepMetric
	m.done(ctx, step, buildStart)

	// Verify QueueTime is calculated using ExecutionStartTimestamp (startTime - queuedTime = 5s)
	expectedQueueTime := IntervalMetric(queueDuration)
	if m.QueueTime != expectedQueueTime {
		t.Errorf("QueueTime = %v, want %v", m.QueueTime, expectedQueueTime)
	}

	// Verify ExecTime is calculated correctly (endTime - startTime = 2s)
	expectedExecTime := IntervalMetric(execDuration)
	if m.ExecTime != expectedExecTime {
		t.Errorf("ExecTime = %v, want %v", m.ExecTime, expectedExecTime)
	}

	// Verify WorkerTime is omitted (0)
	if m.WorkerTime != 0 {
		t.Errorf("WorkerTime = %v, want 0", m.WorkerTime)
	}
}
