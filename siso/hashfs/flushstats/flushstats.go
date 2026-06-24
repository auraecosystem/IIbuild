// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package flushstats collects per-flush stage timings so the
// resource.Network gate controller can be evaluated against data
// instead of guesses.
//
// Four histograms are maintained:
//
//   - SemaWait: time from spawnFlush entry to FlushAdmission.Acquire
//     return. This is the "how busy is the gate?" signal. Under a
//     correctly sized controller most flushes should acquire
//     immediately.
//   - FlushGoroutine: time from acquire to done. Whole-flush wall,
//     dominated by the actual fetch+write.
//   - WriteStreamReadDur/WriteStreamWriteDur: sum of durations spent
//     inside measuringReader.Read and measuringWriter.Write in the
//     streaming WriteDigestData path. These split the flush wall into
//     "blocked on RPC+decompress" vs "blocked on disk". In practice
//     the two interleave inside io.Copy's single goroutine, so
//     rd.dur + wr.dur is a good approximation of the streaming wall.
//   - WriteMmapDur: wall of DownloadTo in the mmap WriteDigestData
//     path. Covers RPC + decompress + mmap-write as one stage; no
//     separate reader/writer split is available there.
//
// Output is via Dump to a caller-provided writer; subcmd/ninja calls
// it at shutdown alongside rpcstats.Print so the artifacts co-locate.
package flushstats

import (
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"
)

// Histograms. Accessed concurrently from every flush goroutine;
// LatencyHist.Observe is internally safe via atomic.Int64 counters.
var (
	SemaWait            LatencyHist
	FlushGoroutine      LatencyHist
	WriteStreamReadDur  LatencyHist
	WriteStreamWriteDur LatencyHist
	WriteMmapDur        LatencyHist

	// Path-mix counters. Bumped by ObserveWriteStream and
	// ObserveWriteMmap so Dump can show how the split shifted between
	// builds.
	streamingWrites atomic.Int64
	mmapWrites      atomic.Int64
)

// ObserveSemaWait records the time spent waiting for FlushAdmission.
func ObserveSemaWait(d time.Duration) { SemaWait.Observe(d) }

// ObserveFlushGoroutine records the total flush-goroutine wall.
func ObserveFlushGoroutine(d time.Duration) { FlushGoroutine.Observe(d) }

// ObserveWriteStream records the streaming-path read and write
// durations at the end of one WriteDigestData call.
func ObserveWriteStream(readDur, writeDur time.Duration) {
	WriteStreamReadDur.Observe(readDur)
	WriteStreamWriteDur.Observe(writeDur)
	streamingWrites.Add(1)
}

// ObserveWriteMmap records the mmap-path download duration.
func ObserveWriteMmap(d time.Duration) {
	WriteMmapDur.Observe(d)
	mmapWrites.Add(1)
}

// Dump writes a summary of all histograms to w.
func Dump(w io.Writer) {
	fmt.Fprintln(w, "\nflush-stage timings (from hashfs/flushstats):")
	total := streamingWrites.Load() + mmapWrites.Load()
	fmt.Fprintf(w, "  path mix: streaming=%d mmap=%d total=%d\n",
		streamingWrites.Load(), mmapWrites.Load(), total)

	dump(w, "sema wait (spawn -> acquire)", &SemaWait)
	dump(w, "flush goroutine (acquire -> done)", &FlushGoroutine)
	dump(w, "write-stream read dur (sum per flush)", &WriteStreamReadDur)
	dump(w, "write-stream write dur (sum per flush)", &WriteStreamWriteDur)
	dump(w, "write-mmap duration (DownloadTo wall)", &WriteMmapDur)
}

func dump(w io.Writer, label string, h *LatencyHist) {
	if h.Total() == 0 {
		return
	}
	fmt.Fprintf(w, "  %s:\n", label)
	h.Print(w, "    ")
}

// LatencyHist is a fixed-bucket histogram over durations. Safe for
// concurrent Observe via atomic bucket counters.
type LatencyHist struct {
	counts [len(latencyBucketsNs) + 1]atomic.Int64
}

var latencyBucketsNs = [...]int64{
	int64(1 * time.Millisecond),
	int64(10 * time.Millisecond),
	int64(50 * time.Millisecond),
	int64(100 * time.Millisecond),
	int64(200 * time.Millisecond),
	int64(500 * time.Millisecond),
	int64(1 * time.Second),
	int64(2 * time.Second),
	int64(5 * time.Second),
	int64(10 * time.Second),
	int64(30 * time.Second),
	int64(60 * time.Second),
	int64(120 * time.Second),
}

var latencyBucketLabels = [...]string{
	"<1ms", "1-10ms", "10-50ms", "50-100ms", "100-200ms", "200-500ms",
	"500ms-1s", "1-2s", "2-5s", "5-10s", "10-30s", "30-60s", "60-120s",
	"120s+",
}

// Observe records a duration into the appropriate bucket.
func (h *LatencyHist) Observe(d time.Duration) {
	ns := d.Nanoseconds()
	for i, b := range latencyBucketsNs {
		if ns < b {
			h.counts[i].Add(1)
			return
		}
	}
	h.counts[len(latencyBucketsNs)].Add(1)
}

// Total returns the number of observations recorded.
func (h *LatencyHist) Total() int64 {
	var t int64
	for i := range h.counts {
		t += h.counts[i].Load()
	}
	return t
}

// Print writes the histogram to w with each line prefixed by indent.
func (h *LatencyHist) Print(w io.Writer, indent string) {
	var total, maxCount int64
	snap := make([]int64, len(h.counts))
	for i := range h.counts {
		snap[i] = h.counts[i].Load()
		total += snap[i]
		if snap[i] > maxCount {
			maxCount = snap[i]
		}
	}
	if total == 0 {
		fmt.Fprintf(w, "%s(no samples)\n", indent)
		return
	}
	const barWidth = 40
	for i, c := range snap {
		pct := 100 * float64(c) / float64(total)
		var bar string
		if maxCount > 0 && c > 0 {
			n := int(float64(c) / float64(maxCount) * barWidth)
			if n == 0 {
				n = 1
			}
			bar = strings.Repeat("#", n)
		}
		fmt.Fprintf(w, "%s%-10s %8d (%5.2f%%) %s\n", indent, latencyBucketLabels[i], c, pct, bar)
	}
}
