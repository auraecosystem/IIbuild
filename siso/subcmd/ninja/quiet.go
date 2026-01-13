// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"context"
	"fmt"
	"os"
	"time"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/ui"
)

// quietUI implements ui.UI and build.StatusReporter,
// and just shows command outputs.
type quietUI struct{}

var _ build.StatusReporter = quietUI{}

func (quietUI) PlanHasTotalSteps(int)          {}
func (quietUI) BuildActionStarted(*build.Step) {}

func (quietUI) BuildActionFinished(step *build.Step) {
	os.Stderr.Write(step.Stderr())
	os.Stdout.Write(step.Stdout())
}

func (quietUI) BuildActionCanceled(*build.Step) {}

func (quietUI) BuildStarted()  {}
func (quietUI) BuildFinished() {}

var _ ui.UI = quietUI{}

func (quietUI) PrintLines(...string)    {}
func (quietUI) NewSpinner() ui.Spinner  { return &quietSpinner{} }
func (quietUI) Infof(string, ...any)    {}
func (quietUI) Warningf(string, ...any) {}
func (quietUI) Errorf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format, args...)
}

type quietSpinner struct {
	cancel context.CancelFunc
}

const heartbeatPeriodSeconds = 30

func (q *quietSpinner) Start(string, ...any) {
	// Run a goroutine that will print the heartbeat on stdout.
	// Use a separate context that gets canceled upon function exit.
	heartbeatContext, cancel := context.WithCancel(context.Background())
	q.cancel = cancel

	go func(ctx context.Context) {
		for range time.Tick(heartbeatPeriodSeconds * time.Second) {
			select {
			case <-ctx.Done():
				// The execution is done, so close this thread.
				return
			default:
				fmt.Fprintf(os.Stdout, ".")
			}
		}
	}(heartbeatContext)
}

func (q *quietSpinner) Stop(error) {
	if q.cancel != nil {
		q.cancel()
	}
}

func (q *quietSpinner) Done(string, ...any) {
	if q.cancel != nil {
		q.cancel()
	}
}
