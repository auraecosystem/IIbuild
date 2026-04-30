// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync/atomic"
	"time"
)

// Instrumentation for the pooled zstd decoder path. Tracks per-call
// counters around (*pooledDecoder) ResetTracked/Read/Close, around
// (*discardableDecoder) Read/Close, and around probeBufPool Get/Put,
// plus a path-split between the pre-buffer sync DecodeAll path and
// the streaming path. Dumped to a configurable file at shutdown and
// optionally on a periodic timer (so OOM-killed runs leave data on
// disk).
//
// Observation only: a handful of atomic adds in the hot path.
// Reverting the instrumentation requires deleting this file plus
// the matching wiring in cas.go (the ResetTracked method, the Read
// overrides, the start/bytesRead/syncPath fields on pooledDecoder
// and discardableDecoder, and the zstdRecord* call sites in
// newDecoder/Close) and the -zstd_stats flag handling in main.go.
// Stripping this file alone will not compile.

const (
	zstdSizeBuckets = 32 // covers [1B..2GiB+) in powers of two
	// 36 covers up to ~68 s, which the streaming path actually
	// reaches: sync-path durations cluster at <100 us but streaming
	// runs into multi-second decodes for the big linker outputs.
	zstdDurBuckets = 36
)

var zstdStats struct {
	// pool decoders (sync path: bufferedDecoder owns a pool entry).
	inFlight      atomic.Int64
	peakInFlight  atomic.Int64
	totalCalls    atomic.Uint64
	totalBytes    atomic.Uint64
	totalDurNanos atomic.Uint64

	// discardable decoders (large-blob path, no pool: each call
	// constructs a fresh zstd.Decoder and Closes it on rd.Close).
	// Tracking concurrent discardable inflight is the metric that
	// answers "would this workload have OOM'd under the pre-fix
	// pool-poisoning regime?" and is the diagnostic signal for
	// unfamiliar workloads (e.g., Android).
	discardableInFlight     atomic.Int64
	discardablePeakInFlight atomic.Int64

	// path split (sync = pre-buffer + DecodeAll fast path; stream = streaming)
	syncPathCalls   atomic.Uint64
	streamPathCalls atomic.Uint64

	// compressedBufPool inflight (independent of decoder inflight,
	// since pre-buffering reads compressed bytes BEFORE acquiring a
	// decoder).
	bufInFlight     atomic.Int64
	bufPeakInFlight atomic.Int64

	// size histograms by bucket = floor(log2(bytes)).
	inputSizes  [zstdSizeBuckets]atomic.Uint64
	inputBytes  [zstdSizeBuckets]atomic.Uint64
	outputSizes [zstdSizeBuckets]atomic.Uint64
	outputBytes [zstdSizeBuckets]atomic.Uint64

	// duration histograms: overall + split by path.
	durations       [zstdDurBuckets]atomic.Uint64
	syncDurations   [zstdDurBuckets]atomic.Uint64
	streamDurations [zstdDurBuckets]atomic.Uint64

	syncDurNanos   atomic.Uint64
	streamDurNanos atomic.Uint64
}

func zstdRecordEnter() int64 {
	v := zstdStats.inFlight.Add(1)
	for {
		cur := zstdStats.peakInFlight.Load()
		if v <= cur || zstdStats.peakInFlight.CompareAndSwap(cur, v) {
			break
		}
	}
	zstdStats.totalCalls.Add(1)
	return v
}

func zstdRecordLeave(bytes int64, dur time.Duration, syncPath bool) {
	zstdStats.inFlight.Add(-1)
	zstdStats.totalBytes.Add(uint64(bytes))
	zstdStats.totalDurNanos.Add(uint64(dur.Nanoseconds()))
	db := durBucket(dur)
	zstdStats.durations[db].Add(1)
	if syncPath {
		zstdStats.syncDurations[db].Add(1)
		zstdStats.syncDurNanos.Add(uint64(dur.Nanoseconds()))
	} else {
		zstdStats.streamDurations[db].Add(1)
		zstdStats.streamDurNanos.Add(uint64(dur.Nanoseconds()))
	}
}

// zstdRecordDiscardableEnter is the discardable-decoder counterpart
// to zstdRecordEnter. discardableDecoder is not pooled, so its
// lifecycle hooks are tracked separately to keep "pool inflight"
// meaningful.
func zstdRecordDiscardableEnter() {
	zstdStats.totalCalls.Add(1)
	v := zstdStats.discardableInFlight.Add(1)
	for {
		cur := zstdStats.discardablePeakInFlight.Load()
		if v <= cur || zstdStats.discardablePeakInFlight.CompareAndSwap(cur, v) {
			break
		}
	}
}

// zstdRecordDiscardableLeave is paired with zstdRecordDiscardableEnter.
// It updates the same total-bytes / total-duration / overall-dur-hist
// counters as zstdRecordLeave, plus the per-path duration hist
// selected by syncPath, but decrements discardableInFlight rather
// than inFlight.
func zstdRecordDiscardableLeave(bytes int64, dur time.Duration, syncPath bool) {
	zstdStats.discardableInFlight.Add(-1)
	zstdStats.totalBytes.Add(uint64(bytes))
	zstdStats.totalDurNanos.Add(uint64(dur.Nanoseconds()))
	db := durBucket(dur)
	zstdStats.durations[db].Add(1)
	if syncPath {
		zstdStats.syncDurations[db].Add(1)
		zstdStats.syncDurNanos.Add(uint64(dur.Nanoseconds()))
	} else {
		zstdStats.streamDurations[db].Add(1)
		zstdStats.streamDurNanos.Add(uint64(dur.Nanoseconds()))
	}
}

// zstdRecordPath records which decoder path was taken for a call.
// syncPath=true means pre-buffer + DecodeAll (small blobs);
// syncPath=false means streaming. compressedLen is meaningful only
// on the sync path.
func zstdRecordPath(syncPath bool, compressedLen int, declaredSize int64) {
	if syncPath {
		zstdStats.syncPathCalls.Add(1)
	} else {
		zstdStats.streamPathCalls.Add(1)
	}
	if compressedLen > 0 {
		zstdStats.inputSizes[sizeBucket(int64(compressedLen))].Add(1)
		zstdStats.inputBytes[sizeBucket(int64(compressedLen))].Add(uint64(compressedLen))
	}
	zstdStats.outputSizes[sizeBucket(declaredSize)].Add(1)
	zstdStats.outputBytes[sizeBucket(declaredSize)].Add(uint64(declaredSize))
}

func zstdRecordBufEnter() {
	v := zstdStats.bufInFlight.Add(1)
	for {
		cur := zstdStats.bufPeakInFlight.Load()
		if v <= cur || zstdStats.bufPeakInFlight.CompareAndSwap(cur, v) {
			break
		}
	}
}

func zstdRecordBufLeave() {
	zstdStats.bufInFlight.Add(-1)
}

func sizeBucket(n int64) int {
	if n <= 0 {
		return 0
	}
	b := 0
	for x := uint64(n); x > 1; x >>= 1 {
		b++
	}
	if b >= zstdSizeBuckets {
		b = zstdSizeBuckets - 1
	}
	return b
}

func durBucket(d time.Duration) int {
	n := d.Nanoseconds()
	if n <= 0 {
		return 0
	}
	b := 0
	for x := uint64(n); x > 1; x >>= 1 {
		b++
	}
	if b >= zstdDurBuckets {
		b = zstdDurBuckets - 1
	}
	return b
}

// DumpZstdStats writes accumulated stats to path. Idempotent.
func DumpZstdStats(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeZstdStats(f)
}

// StartPeriodicZstdStats writes stats to path every interval until
// the returned stop func is called or ctx is cancelled.
func StartPeriodicZstdStats(ctx context.Context, path string, interval time.Duration) (stop func()) {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				_ = DumpZstdStats(path)
				return
			case <-ctx.Done():
				_ = DumpZstdStats(path)
				return
			case <-t.C:
				_ = DumpZstdStats(path)
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func writeZstdStats(w io.Writer) error {
	calls := zstdStats.totalCalls.Load()
	bytes := zstdStats.totalBytes.Load()
	durN := zstdStats.totalDurNanos.Load()
	peak := zstdStats.peakInFlight.Load()
	inflight := zstdStats.inFlight.Load()
	discardablePeak := zstdStats.discardablePeakInFlight.Load()
	discardableInflight := zstdStats.discardableInFlight.Load()
	syncCalls := zstdStats.syncPathCalls.Load()
	streamCalls := zstdStats.streamPathCalls.Load()
	bufPeak := zstdStats.bufPeakInFlight.Load()
	bufInflight := zstdStats.bufInFlight.Load()

	fmt.Fprintln(w, "siso reapi zstd pooled decode stats")
	fmt.Fprintf(w, "  generated: %s\n", time.Now().Format(time.RFC3339Nano))
	fmt.Fprintf(w, "  GOMAXPROCS: %d\n", runtime.GOMAXPROCS(0))
	fmt.Fprintf(w, "  total calls: %d\n", calls)
	fmt.Fprintf(w, "  total decompressed bytes: %s\n", humanBytes(bytes))
	fmt.Fprintln(w)
	fmt.Fprintln(w, "pool decoders (sync path):")
	fmt.Fprintf(w, "  current inflight: %d\n", inflight)
	fmt.Fprintf(w, "  peak inflight: %d\n", peak)
	if calls > 0 {
		fmt.Fprintf(w, "  mean per-call duration (overall): %s\n", time.Duration(durN/calls))
		fmt.Fprintf(w, "  total decode time (overall): %s\n", time.Duration(durN))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "discardable decoders (large-blob path, no pool):")
	fmt.Fprintf(w, "  current inflight: %d\n", discardableInflight)
	fmt.Fprintf(w, "  peak inflight: %d\n", discardablePeak)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "compressedBufPool (pre-buffer path only):")
	fmt.Fprintf(w, "  current inflight: %d\n", bufInflight)
	fmt.Fprintf(w, "  peak inflight: %d\n", bufPeak)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "path split:")
	fmt.Fprintf(w, "  sync (pre-buffer DecodeAll): %d\n", syncCalls)
	fmt.Fprintf(w, "  streaming: %d\n", streamCalls)
	if total := syncCalls + streamCalls; total > 0 {
		fmt.Fprintf(w, "  sync %% of total: %.2f%%\n", 100.0*float64(syncCalls)/float64(total))
	}
	fmt.Fprintln(w)
	writeBucketHist(w, "input (compressed) size:", &zstdStats.inputSizes, &zstdStats.inputBytes)
	writeBucketHist(w, "output (decompressed) size:", &zstdStats.outputSizes, &zstdStats.outputBytes)

	if syncCalls > 0 {
		fmt.Fprintf(w, "mean per-call duration (sync path): %s\n", time.Duration(zstdStats.syncDurNanos.Load()/syncCalls))
	}
	if streamCalls > 0 {
		fmt.Fprintf(w, "mean per-call duration (streaming path): %s\n", time.Duration(zstdStats.streamDurNanos.Load()/streamCalls))
	}
	fmt.Fprintln(w)
	writeDurHist(w, "per-call duration (overall):", &zstdStats.durations)
	writeDurHist(w, "per-call duration (sync path):", &zstdStats.syncDurations)
	writeDurHist(w, "per-call duration (streaming path):", &zstdStats.streamDurations)
	return nil
}

func writeBucketHist(w io.Writer, label string, counts *[zstdSizeBuckets]atomic.Uint64, byteSums *[zstdSizeBuckets]atomic.Uint64) {
	fmt.Fprintln(w, label)
	fmt.Fprintln(w, "  bucket           count       bytes")
	for i := 0; i < zstdSizeBuckets; i++ {
		c := counts[i].Load()
		if c == 0 {
			continue
		}
		b := byteSums[i].Load()
		fmt.Fprintf(w, "  <%-15s %10d %12s\n", humanBytes(uint64(1)<<uint(i+1)), c, humanBytes(b))
	}
	fmt.Fprintln(w)
}

func writeDurHist(w io.Writer, label string, counts *[zstdDurBuckets]atomic.Uint64) {
	fmt.Fprintln(w, label)
	fmt.Fprintln(w, "  bucket           count")
	for i := 0; i < zstdDurBuckets; i++ {
		c := counts[i].Load()
		if c == 0 {
			continue
		}
		fmt.Fprintf(w, "  <%-15s %10d\n", time.Duration(int64(1)<<uint(i+1)), c)
	}
	fmt.Fprintln(w)
}

func humanBytes(n uint64) string {
	const (
		ki = uint64(1) << 10
		mi = uint64(1) << 20
		gi = uint64(1) << 30
		ti = uint64(1) << 40
	)
	switch {
	case n >= ti:
		return fmt.Sprintf("%.2f TiB", float64(n)/float64(ti))
	case n >= gi:
		return fmt.Sprintf("%.2f GiB", float64(n)/float64(gi))
	case n >= mi:
		return fmt.Sprintf("%.2f MiB", float64(n)/float64(mi))
	case n >= ki:
		return fmt.Sprintf("%.2f KiB", float64(n)/float64(ki))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
