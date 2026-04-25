// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"fmt"
	"sync/atomic"
	"time"
)

// Stats aggregates per-phase counters across all scandeps work in a
// process. Cmd.Digest's depsscan field gives a per-action total but
// hides where the time goes inside scandeps (file open vs cppScan vs
// sema wait vs path-table mutation, etc.). End of build, Stats lets
// us see the breakdown so we know which phase is worth optimizing.
//
// Every counter is atomic.Int64 so updates from concurrent goroutines
// don't need a lock. Adding a counter is one atomic add per call,
// negligible compared to the millisecond-scale work scandeps does per
// step.
type Stats struct {
	// scanner.find: outermost per-#include resolution loop.
	FindCalls   atomic.Int64
	FindNanos   atomic.Int64

	// fsview.get: search a (dir, name) pair.
	FsviewGetCalls atomic.Int64
	FsviewGetNanos atomic.Int64

	// fsview.scanFile: read + parse one header file.
	ScanFileCalls atomic.Int64
	ScanFileNanos atomic.Int64

	// fs.readFile: byte read from hashfs (subset of scanFile).
	ReadFileCalls atomic.Int64
	ReadFileNanos atomic.Int64

	// CPPScan: parse buffer for #include / #define (subset of scanFile).
	CPPScanCalls atomic.Int64
	CPPScanNanos atomic.Int64

	// cppScanSema wait time: how long callers blocked on the
	// scanner concurrency cap. This is the gap between asking for
	// the sema and getting it. High values mean increasing
	// SISO_LIMITS=cppscan would help.
	CPPScanSemaWaitNanos atomic.Int64

	// Cache hits/misses inside fsview. Hit means we already had a
	// scanResult for this header and skipped re-parsing. Miss means
	// we did the read+parse (counted in ScanFile* above).
	FsviewHits   atomic.Int64
	FsviewMisses atomic.Int64

	// pathIntern hits/misses. The path table dedupes string copies
	// for paths seen across many actions.
	InternCalls atomic.Int64
	InternNanos atomic.Int64

	// IndexShortCircuit counts fsview.get calls that returned
	// ErrNotExist via the global inverted index. High share = the
	// index is doing useful work.
	IndexShortCircuit atomic.Int64
}

// DefaultStats is the process-level counter that scandeps internals
// update. Exposed so the Builder can call .Report() at end of build.
var DefaultStats = &Stats{}

// Reset zeros all counters. Useful for tests and for sub-Build
// invocations that want their own measurement.
func (s *Stats) Reset() {
	s.FindCalls.Store(0)
	s.FindNanos.Store(0)
	s.FsviewGetCalls.Store(0)
	s.FsviewGetNanos.Store(0)
	s.ScanFileCalls.Store(0)
	s.ScanFileNanos.Store(0)
	s.ReadFileCalls.Store(0)
	s.ReadFileNanos.Store(0)
	s.CPPScanCalls.Store(0)
	s.CPPScanNanos.Store(0)
	s.CPPScanSemaWaitNanos.Store(0)
	s.FsviewHits.Store(0)
	s.FsviewMisses.Store(0)
	s.InternCalls.Store(0)
	s.InternNanos.Store(0)
}

// Report formats a multi-line summary suitable for end-of-build
// logging. Phase rows show (count, sum, avg) so the reader can spot
// either a hot per-call path (high avg) or a high-frequency hot path
// (high count, low avg). Empty-counter rows are omitted.
func (s *Stats) Report() string {
	if s == nil {
		return ""
	}
	type row struct {
		name  string
		calls int64
		ns    int64
	}
	rows := []row{
		{"scanner.find", s.FindCalls.Load(), s.FindNanos.Load()},
		{"fsview.get", s.FsviewGetCalls.Load(), s.FsviewGetNanos.Load()},
		{"fsview.scanFile", s.ScanFileCalls.Load(), s.ScanFileNanos.Load()},
		{"  fs.readFile", s.ReadFileCalls.Load(), s.ReadFileNanos.Load()},
		{"  CPPScan", s.CPPScanCalls.Load(), s.CPPScanNanos.Load()},
		{"  cppScanSema wait", 0, s.CPPScanSemaWaitNanos.Load()},
		{"path intern", s.InternCalls.Load(), s.InternNanos.Load()},
	}
	out := "scandeps stats:\n"
	out += fmt.Sprintf("  %-22s %12s %12s %12s\n", "phase", "calls", "sum", "avg")
	for _, r := range rows {
		if r.calls == 0 && r.ns == 0 {
			continue
		}
		var avg string
		if r.calls > 0 {
			avg = fmt.Sprintf("%.2fus", float64(r.ns)/float64(r.calls)/1000)
		} else {
			avg = "-"
		}
		out += fmt.Sprintf("  %-22s %12d %12s %12s\n",
			r.name, r.calls, time.Duration(r.ns).String(), avg)
	}
	hits := s.FsviewHits.Load()
	misses := s.FsviewMisses.Load()
	if hits+misses > 0 {
		out += fmt.Sprintf("  fsview cache: %d hits, %d misses (%.1f%% hit)\n",
			hits, misses, 100*float64(hits)/float64(hits+misses))
	}
	idx := s.IndexShortCircuit.Load()
	getCalls := s.FsviewGetCalls.Load()
	if getCalls > 0 && idx > 0 {
		out += fmt.Sprintf("  index shortcircuits: %d / %d fsview.get (%.1f%%)\n",
			idx, getCalls, 100*float64(idx)/float64(getCalls))
	}
	return out
}
