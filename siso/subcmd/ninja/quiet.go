// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/ui"
)

// quietStatus tracks the overall build progress (finished vs total steps)
// to be shared and displayed by quietSpinner.
type quietStatus struct {
	mu    sync.Mutex
	total int
	done  int
}

// quietUI implements ui.UI and build.StatusReporter,
// and just shows command outputs.
type quietUI struct {
	heartbeatPeriod time.Duration
	status          *quietStatus
}

var _ build.StatusReporter = quietUI{}

func (ui quietUI) PlanHasTotalSteps(total int) {
	if ui.status == nil {
		return
	}
	ui.status.mu.Lock()
	defer ui.status.mu.Unlock()
	ui.status.total = total
}
func (quietUI) BuildActionStarted(*build.Step, time.Time) {}

func (ui quietUI) BuildActionFinished(step *build.Step) {
	os.Stderr.Write(step.Stderr())
	os.Stdout.Write(step.Stdout())
	if ui.status == nil {
		return
	}
	ui.status.mu.Lock()
	defer ui.status.mu.Unlock()
	ui.status.done++
}

func (ui quietUI) BuildActionCanceled(*build.Step) {
	if ui.status == nil {
		return
	}
	ui.status.mu.Lock()
	defer ui.status.mu.Unlock()
	ui.status.done++
}

func (quietUI) BuildStarted()  {}
func (quietUI) BuildFinished() {}

var _ ui.UI = quietUI{}

func (quietUI) PrintLines(...string) {}
func (ui quietUI) NewSpinner() ui.Spinner {
	return &quietSpinner{
		heartbeatPeriod: ui.heartbeatPeriod,
		status:          ui.status,
	}
}
func (quietUI) Printf(string, ...any)   {}
func (quietUI) Infof(string, ...any)    {}
func (quietUI) Warningf(string, ...any) {}
func (quietUI) Errorf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format, args...)
}

type quietSpinner struct {
	cancel          context.CancelFunc
	stopped         chan struct{}
	heartbeatPeriod time.Duration
	status          *quietStatus
}

func (q *quietSpinner) Start(string, ...any) {
	if q.heartbeatPeriod == 0 {
		return
	}

	q.stopped = make(chan struct{})
	// Run a goroutine that will print the heartbeat on stdout.
	// Use a separate context that gets canceled upon function exit.
	heartbeatContext, cancel := context.WithCancel(context.Background())
	q.cancel = cancel

	go func(ctx context.Context) {
		defer close(q.stopped)
		ticker := time.NewTicker(q.heartbeatPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if q.status != nil {
					q.status.mu.Lock()
					total := q.status.total
					done := q.status.done
					q.status.mu.Unlock()
					if total > 0 {
						fmt.Fprintf(os.Stdout, "[%d/%d]\n", done, total)
						continue
					}
				}
				fmt.Fprintf(os.Stdout, ".")
			}
		}
	}(heartbeatContext)
}

func (q *quietSpinner) Stop(error) {
	if q.cancel != nil {
		q.cancel()
	}
	if q.stopped != nil {
		<-q.stopped
	}
}

func (q *quietSpinner) Done(string, ...any) {
	if q.cancel != nil {
		q.cancel()
	}
	if q.stopped != nil {
		<-q.stopped
	}
}
