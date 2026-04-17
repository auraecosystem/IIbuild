// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/o11y/resultstore"
	"go.chromium.org/build/siso/ui"
)

// activeItems is the number of running steps shown below the summary
// line on terminal progress. The tick renders a fixed frame of this
// many rows (padded if fewer steps are running) so PrintLines can
// redraw the same region in place.
const activeItems = 5

type progress struct {
	started    time.Time
	verbose    bool
	numLocal   atomic.Int32
	mu         sync.Mutex
	ts         time.Time
	consoleCmd *execute.Cmd

	// rendered is set true after the first render() has drawn the frame.
	// The first draw appends below the existing output (startup log,
	// spinner results, build-start message); subsequent draws redraw in
	// place. Accessed only from the update goroutine.
	rendered bool

	// topActives holds up to activeItems oldest live steps, sorted
	// ascending by startTime. update() populates it each tick as part
	// of the filter pass; render() consumes it directly. Owned by the
	// update goroutine so no mutex is needed.
	topActives []*stepInfo

	// linesBuf is a scratch buffer reused across render() calls so the
	// tick does not allocate a fresh slice every 100ms. Accessed only
	// from the update goroutine.
	linesBuf []string

	resultstoreUploader *resultstore.Uploader

	actives       []*stepInfo
	done          chan struct{}
	stopOnce      sync.Once
	updateStopped chan struct{}
	count         atomic.Int64
}

type stepInfo struct {
	step *Step
	desc string
}

func (p *progress) start(ctx context.Context, b *Builder) {
	p.started = time.Now()
	p.verbose = b.verbose
	p.resultstoreUploader = b.resultstoreUploader
	p.done = make(chan struct{})
	p.updateStopped = make(chan struct{})
	go p.update(ctx, b)
}

func (p *progress) startConsoleCmd(cmd *execute.Cmd) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cmd.ConsoleOut = new(atomic.Bool)
	p.consoleCmd = cmd
}

func (p *progress) finishConsoleCmd() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.consoleCmd = nil
}

func (p *progress) update(ctx context.Context, b *Builder) {
	lastUpdate := time.Now()
	defer close(p.updateStopped)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.count.Add(1)
			p.mu.Lock()
			// Drop every done step from p.actives. A done step left in
			// the slice would otherwise inflate the divisor for the
			// weighted duration below (addWeightedDuration drops the
			// share that lands on a done step). Fuse the top activeItems
			// oldest live steps into p.topActives during the same pass
			// so render() can skip its own O(n log n) sort over p.actives.
			for i := range p.topActives {
				p.topActives[i] = nil
			}
			p.topActives = p.topActives[:0]
			n := 0
			for _, s := range p.actives {
				if s.step.Done() {
					continue
				}
				p.actives[n] = s
				n++
				p.insertTopActive(s)
			}
			for i := n; i < len(p.actives); i++ {
				p.actives[i] = nil
			}
			p.actives = p.actives[:n]
			if len(p.actives) > 0 {
				d := time.Since(lastUpdate)
				wd := d / time.Duration(len(p.actives))
				lastUpdate = time.Now()
				for _, s := range p.actives {
					s.step.addWeightedDuration(wd)
				}
			}
			p.mu.Unlock()
			p.render(b)
		}
	}
}

// insertTopActive maintains p.topActives as the activeItems oldest
// live steps seen so far this tick, sorted ascending by startTime.
// The last slot is the newest (largest startTime) of the K kept, so
// a candidate only replaces it when its startTime is strictly older;
// from there it bubbles left until the order is restored. Linear in
// K per call (K is 5), so O(n*K) per tick total with no allocation.
func (p *progress) insertTopActive(s *stepInfo) {
	n := len(p.topActives)
	if n == activeItems && !s.step.startTime.Before(p.topActives[n-1].step.startTime) {
		return
	}
	if n < activeItems {
		p.topActives = append(p.topActives, s)
		n++
	} else {
		p.topActives[n-1] = s
	}
	for i := n - 1; i > 0; i-- {
		if !p.topActives[i].step.startTime.Before(p.topActives[i-1].step.startTime) {
			break
		}
		p.topActives[i], p.topActives[i-1] = p.topActives[i-1], p.topActives[i]
	}
}

// render draws the terminal progress frame: one summary line followed
// by up to activeItems step lines, each showing that step's
// servDuration, phase, and description. The frame size is fixed so
// PrintLines can redraw the same region in place. Non terminal and
// verbose modes do not render a frame; events handle their own output
// through progress.step.
func (p *progress) render(b *Builder) {
	if !ui.IsTerminal() || p.verbose {
		return
	}

	p.mu.Lock()
	if p.consoleCmd != nil && p.consoleCmd.ConsoleOut != nil && p.consoleCmd.ConsoleOut.Load() {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	// p.topActives was populated by the update tick immediately before
	// this call, sorted ascending by startTime and capped at activeItems.
	snapshot := p.topActives

	dur := ui.FormatDuration(time.Since(b.start))
	stat := b.stats.stats()

	runProgress := func(waits, servs int) string {
		if waits > 0 {
			return ui.SGR(ui.BackgroundRed, fmt.Sprintf("%d", waits+servs))
		}
		return fmt.Sprintf("%d", servs)
	}
	preprocWaits := b.preprocSema.NumWaits()
	preprocServs := b.preprocSema.NumServs()
	preprocProgress := runProgress(preprocWaits, preprocServs)

	localWaits := b.localSema.NumWaits()
	localServs := b.localSema.NumServs()
	for _, pool := range b.poolSemas {
		localWaits += pool.NumWaits()
		localServs += pool.NumServs()
	}
	// no wait for fastLocalSema since it only use TryAcquire,
	// so no need to count b.fastLocalSema.NumWaits.
	// fastLocal step also acquires localSema,
	// so no need to count b.fastLocalSema.NumServ.
	p.numLocal.Store(int32(localWaits + localServs))
	localProgress := runProgress(localWaits, localServs)

	remoteWaits := b.remoteSema.NumWaits() + b.reproxySema.NumWaits() + b.rewrapSema.NumWaits()
	remoteServs := b.remoteSema.NumServs() + b.reproxySema.NumServs() + b.rewrapSema.NumServs()
	remoteProgress := runProgress(remoteWaits, remoteServs)

	flushWaits := hashfs.FlushSemaphore.NumWaits()
	flushServs := hashfs.FlushSemaphore.NumServs()
	flushProgress := runProgress(flushWaits, flushServs)

	var stepsPerSec string
	if stat.Done-stat.Skipped > 0 {
		stepsPerSec = fmt.Sprintf("%.1f/s ", float64(stat.Done-stat.Skipped)/time.Since(p.started).Seconds())
	}
	var cacheHitRatio string
	if stat.Remote+stat.CacheHit > 0 {
		// Use floor to avoid rounding up to 100% when there are cache misses.
		cacheHitRatio = fmt.Sprintf("cache:%5.02f%% ", math.Floor(float64(stat.CacheHit)/float64(stat.CacheHit+stat.Remote)*10000)/100.0)
	}
	var fallback string
	if stat.LocalFallback > 0 {
		fallback = "fallback:" + ui.SGR(ui.BackgroundRed, fmt.Sprintf("%d", stat.LocalFallback)) + " "
	}
	var cacheWrite string
	if stat.CacheWrite > 0 {
		cacheWrite = fmt.Sprintf("cache-write:%d(err:%d) ", stat.CacheWrite, stat.CacheWriteErr)
	}
	var retry string
	if stat.RemoteRetry > 0 {
		retry = "retry:" + ui.SGR(ui.BackgroundRed, fmt.Sprintf("%d", stat.RemoteRetry)) + " "
	}
	b.statusReporter.PlanHasTotalSteps(stat.Total - stat.Skipped)

	lines := p.linesBuf[:0]
	lines = append(lines, fmt.Sprintf("[%d/%d] %s pre:%s local:%s remote:%s fetch:%s %s%s%s%s%s",
		stat.Done-stat.Skipped, stat.Total-stat.Skipped,
		dur,
		preprocProgress, localProgress, remoteProgress, flushProgress,
		stepsPerSec, cacheHitRatio, cacheWrite, fallback, retry,
	))

	for _, si := range snapshot {
		phase := si.step.phase()
		d := si.step.servDuration()
		durStr := "      "
		if d > 0 {
			durStr = fmt.Sprintf("%6s", ui.FormatDuration(d))
		}
		msg := fmt.Sprintf("  %s [%s] %s", durStr, phase, si.desc)
		switch phase {
		case stepFallbackWait, stepFallbackRun, stepRetryWait, stepRetryRun:
			msg = ui.SGR(ui.Red, msg)
		}
		lines = append(lines, msg)
	}
	// Pad with a single space so PrintLines still writes (and counts)
	// the line. Empty strings are skipped by writeLinesMaxWidth and
	// would desynchronize the clear and write line counts.
	for len(lines) < activeItems+1 {
		lines = append(lines, " ")
	}
	// Trailing "\n" msg writes only a separator, so the cursor lands on
	// a blank row below the last frame row. That makes the cursor
	// position stable between ticks regardless of the last step line's
	// length, and leaves a clean row for any content written below the
	// frame (failures, final build summary).
	lines = append(lines, "\n")
	// Save the grown slice back so subsequent ticks reuse the capacity.
	// Must happen before the first-render branch below, which
	// reallocates into a separate slice for the one-time prepend.
	p.linesBuf = lines

	if !p.rendered {
		// First draw: append the frame below existing output (startup
		// log, build-start message) instead of clearing it. PrintLines
		// skips its clearing path when msgs[0] is exactly "\n", and the
		// embedded newline on the summary line pushes the frame onto a
		// fresh row below whatever text was already there.
		lines[0] = "\n" + lines[0]
		lines = append([]string{"\n"}, lines...)
		p.rendered = true
	}

	ui.Default.PrintLines(lines...)

	p.mu.Lock()
	p.ts = time.Now()
	p.mu.Unlock()
}

func (p *progress) stop() {
	p.stopOnce.Do(func() {
		close(p.done)
	})
	<-p.updateStopped
}

// clearFrame erases the activeItems+2 rows of the terminal frame last
// drawn by render (the summary line, activeItems step or pad rows, and
// the trailing blank row), leaving the cursor at the top of that
// region so the caller can overwrite it with a final message. No op
// when a terminal frame was never drawn (non terminal UI, verbose
// mode, or no prior render). Not safe to call while the tick goroutine
// is still running; the caller must stop() first.
func (p *progress) clearFrame() {
	if !ui.IsTerminal() || p.verbose || !p.rendered {
		return
	}
	var buf strings.Builder
	for range activeItems + 1 {
		buf.WriteString("\r\033[K\033[A")
	}
	buf.WriteString("\r\033[K")
	os.Stdout.WriteString(buf.String())
}

func (p *progress) report(format string, args ...any) {
	p.mu.Lock()
	t := p.ts
	p.mu.Unlock()
	var msg string
	if p.resultstoreUploader != nil {
		msg = fmt.Sprintf(format, args...)
		p.resultstoreUploader.AddBuildLog(msg + "\n")
	}
	if ui.IsTerminal() && time.Since(t) < 500*time.Millisecond {
		return
	}
	if msg == "" {
		msg = fmt.Sprintf(format, args...)
	}
	ui.Default.PrintLines(msg)
	p.mu.Lock()
	p.ts = time.Now()
	p.mu.Unlock()
}

const (
	progressPrefixCacheHit   = "c "
	progressPrefixStart      = "S "
	progressPrefixFinish     = "F "
	progressPrefixCacheWrite = "W "
	progressPrefixRetry      = "r "
	progressPrefixFallback   = "f "
)

func (p *progress) step(b *Builder, step *Step, s string) {
	p.mu.Lock()
	if step != nil {
		if strings.HasPrefix(s, progressPrefixStart) {
			p.actives = append(p.actives, &stepInfo{
				step: step,
				desc: step.cmd.Desc,
			})
		}
	}
	p.mu.Unlock()
	dur := ui.FormatDuration(time.Since(b.start))
	stat := b.stats.stats()
	if step != nil && p.resultstoreUploader != nil {
		switch {
		case strings.HasPrefix(s, progressPrefixStart),
			strings.HasPrefix(s, progressPrefixFinish),
			strings.HasPrefix(s, progressPrefixCacheHit):
			p.resultstoreUploader.AddBuildLog(fmt.Sprintf("[%d/%d] %s %s\n",
				stat.Done-stat.Skipped, stat.Total-stat.Skipped,
				dur,
				s))
		}
	}
	var outputResult string
	if strings.HasPrefix(s, progressPrefixFinish) && step != nil {
		outputResult = step.cmd.OutputResult()
	}
	if ui.IsTerminal() && !p.verbose {
		// The tick-driven render() owns the terminal frame. Event
		// output (including stdout/stderr captured on step finish) is
		// persisted to the output log by run_step.logOutput and
		// surfaced inline only by -verbose mode, so the frame stays
		// stable and scrollback is preserved.
		return
	}
	// will output if
	//  - not terminal
	//  - verbose mode
	//  - has output result
	var lines []string
	msg := s
	switch {
	case p.verbose:
		if strings.HasPrefix(s, progressPrefixStart) && step != nil {
			msg = fmt.Sprintf("[%d/%d] %s %s",
				stat.Done-stat.Skipped, stat.Total-stat.Skipped,
				dur,
				step.def.Binding("command"))
			ui.Default.Printf("%s\n", msg)
		} else if strings.HasPrefix(s, progressPrefixFinish) && step != nil {
			msg = fmt.Sprintf("[%d/%d] %s %s",
				stat.Done-stat.Skipped, stat.Total-stat.Skipped,
				dur,
				step.def.Binding("command"))
			if outputResult != "" {
				msg += "\n" + outputResult + "\n"
			}
			ui.Default.Printf("%s\n", msg)
		} else if step == nil {
			ui.Default.Printf("%s\n", msg)
		}
	case ui.IsTerminal():
		runProgress := func(waits, servs int) string {
			if waits > 0 {
				return ui.SGR(ui.BackgroundRed, fmt.Sprintf("%d", waits+servs))
			}
			return fmt.Sprintf("%d", servs)
		}
		preprocWaits := b.preprocSema.NumWaits()
		preprocServs := b.preprocSema.NumServs()
		preprocProgress := runProgress(preprocWaits, preprocServs)

		localWaits := b.localSema.NumWaits()
		localServs := b.localSema.NumServs()
		for _, p := range b.poolSemas {
			localWaits += p.NumWaits()
			localServs += p.NumServs()
		}
		// no wait for fastLocalSema since it only use TryAcquire,
		// so no need to count b.fastLocalSema.NumWaits.
		// fastLocal step also acquires localSema,
		// so no need to count b.fastLocalSema.NumServ.
		p.numLocal.Store(int32(localWaits + localServs))
		localProgress := runProgress(localWaits, localServs)

		remoteWaits := b.remoteSema.NumWaits()
		remoteServs := b.remoteSema.NumServs()
		remoteWaits += b.reproxySema.NumWaits()
		remoteServs += b.reproxySema.NumServs()
		remoteWaits += b.rewrapSema.NumWaits()
		remoteServs += b.rewrapSema.NumServs()
		remoteProgress := runProgress(remoteWaits, remoteServs)

		flushWaits := hashfs.FlushSemaphore.NumWaits()
		flushServs := hashfs.FlushSemaphore.NumServs()
		flushProgress := runProgress(flushWaits, flushServs)

		var stepsPerSec string
		if stat.Done-stat.Skipped > 0 {
			stepsPerSec = fmt.Sprintf("%.1f/s ", float64(stat.Done-stat.Skipped)/time.Since(p.started).Seconds())
		}
		var cacheHitRatio string
		if stat.Remote+stat.CacheHit > 0 {
			// Use floor to avoid rounding up to 100% when there are cache misses.
			cacheHitRatio = fmt.Sprintf("cache:%5.02f%% ", math.Floor(float64(stat.CacheHit)/float64(stat.CacheHit+stat.Remote)*10000)/100.0)
		}
		var fallback string
		if stat.LocalFallback > 0 {
			fallback = "fallback:" + ui.SGR(ui.BackgroundRed, fmt.Sprintf("%d", stat.LocalFallback)) + " "
		}
		var CacheWrite string
		if stat.CacheWrite > 0 {
			CacheWrite = fmt.Sprintf("cache-write:%d(err:%d) ", stat.CacheWrite, stat.CacheWriteErr)
		}
		var retry string
		if stat.RemoteRetry > 0 {
			retry = "retry:" + ui.SGR(ui.BackgroundRed, fmt.Sprintf("%d", stat.RemoteRetry)) + " "
		}
		if outputResult == "" {
			lines = append(lines, fmt.Sprintf("pre:%s local:%s remote:%s fetch:%s %s%s%s%s%s",
				preprocProgress,
				localProgress,
				remoteProgress,
				flushProgress,
				stepsPerSec,
				cacheHitRatio,
				CacheWrite,
				fallback,
				retry,
			))
		}
		fallthrough
	default:
		if step != nil {
			b.statusReporter.PlanHasTotalSteps(stat.Total - stat.Skipped)
			msg = fmt.Sprintf("[%d/%d] %s %s",
				stat.Done-stat.Skipped, stat.Total-stat.Skipped,
				dur,
				s)
			if outputResult != "" {
				if !ui.IsTerminal() {
					outputResult = "\n" + outputResult
				}
			}
		}
		lines = append(lines, msg)
		if outputResult != "" {
			if ui.IsTerminal() {
				// 2 more lines, so outputResult won't
				// be overwritten by next progress report.
				lines = append(lines, "\n"+outputResult+"\n", "\n", "\n")
			} else {
				lines = append(lines, outputResult+"\n")
			}
		}
		ui.Default.PrintLines(lines...)
	}
	p.mu.Lock()
	p.ts = time.Now()
	p.mu.Unlock()
}

type ActiveStepInfo struct {
	ID    string
	Desc  string
	Phase string

	// step duration since when it's ready to run.
	Dur string

	// step accumulated service duration (local exec, or remote call).
	// not including local execution queue, remote execution queue,
	// but including all of remote call (reapi or reproxy), uploading
	// inputs, downloading outputs etc.
	ServDur string
}

func (p *progress) ActiveSteps() []ActiveStepInfo {
	p.mu.Lock()
	actives := make([]*stepInfo, len(p.actives))
	copy(actives, p.actives)
	p.mu.Unlock()
	now := time.Now()
	var as []*stepInfo
	for _, s := range actives {
		phase := s.step.phase().String()
		if phase == "done" {
			continue
		}
		as = append(as, s)
	}
	sort.Slice(as, func(i, j int) bool {
		return as[i].step.startTime.Before(as[j].step.startTime)
	})

	activeSteps := make([]ActiveStepInfo, 0, len(as))
	for _, s := range as {
		phase := s.step.phase().String()
		if phase == "done" {
			continue
		}
		var servDur string
		if dur := s.step.servDuration(); dur > 0 {
			servDur = ui.FormatDuration(dur)
		}
		activeSteps = append(activeSteps, ActiveStepInfo{
			ID:      s.step.String(),
			Desc:    s.desc,
			Phase:   phase,
			Dur:     ui.FormatDuration(now.Sub(s.step.startTime)),
			ServDur: servDur,
		})
	}
	return activeSteps
}
