// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resource

import (
	"sync/atomic"
	"time"
)

// windowHist is a fixed-bucket histogram of RPC durations observed
// during a single window. Observations are lock-free; SnapshotAndReset
// drains the counts and returns the approximate median and total
// sample count. Designed to be drained once per controller tick.
//
// Buckets are chosen to give ~50-100ms precision in the 100-500ms
// range where the TTFB median typically lives on Chrome cache-warm.
type windowHist struct {
	counts [len(windowHistBucketsNs) + 1]atomic.Int64
}

var windowHistBucketsNs = [...]int64{
	int64(5 * time.Millisecond),
	int64(10 * time.Millisecond),
	int64(20 * time.Millisecond),
	int64(50 * time.Millisecond),
	int64(75 * time.Millisecond),
	int64(100 * time.Millisecond),
	int64(150 * time.Millisecond),
	int64(200 * time.Millisecond),
	int64(300 * time.Millisecond),
	int64(400 * time.Millisecond),
	int64(500 * time.Millisecond),
	int64(700 * time.Millisecond),
	int64(1 * time.Second),
	int64(2 * time.Second),
	int64(5 * time.Second),
	int64(10 * time.Second),
}

// observe adds one sample.
func (h *windowHist) observe(d time.Duration) {
	if d <= 0 {
		return
	}
	ns := d.Nanoseconds()
	for i, edge := range windowHistBucketsNs {
		if ns < edge {
			h.counts[i].Add(1)
			return
		}
	}
	h.counts[len(windowHistBucketsNs)].Add(1)
}

// snapshotAndReset atomically drains the counters and returns the
// number of samples, approximate mean (via bucket mid-points), p50,
// and p25. Also returns p25BucketCount so callers can apply a quorum
// before pushing p25 into any downstream aggregator.
func (h *windowHist) snapshotAndReset() (total int64, mean, p50, p25 time.Duration, p25BucketCount int64) {
	snap := make([]int64, len(h.counts))
	for i := range h.counts {
		snap[i] = h.counts[i].Swap(0)
		total += snap[i]
	}
	if total == 0 {
		return 0, 0, 0, 0, 0
	}
	p50, _ = percentile(snap, total, (total+1)/2)
	p25, p25BucketCount = percentile(snap, total, (total+3)/4)
	// Mean: sum of (bucket mid-point × count) / total. Cheap.
	var sumNs int64
	for i, c := range snap {
		if c == 0 {
			continue
		}
		var lo, hi int64
		if i == 0 {
			lo = 0
		} else {
			lo = windowHistBucketsNs[i-1]
		}
		if i < len(windowHistBucketsNs) {
			hi = windowHistBucketsNs[i]
		} else {
			hi = windowHistBucketsNs[len(windowHistBucketsNs)-1] * 2
		}
		mid := (lo + hi) / 2
		sumNs += mid * c
	}
	mean = time.Duration(sumNs / total)
	return total, mean, p50, p25, p25BucketCount
}

// percentile finds the 1-indexed target-th sample in a bucket
// histogram and returns it interpolated within the containing
// bucket, plus the count of samples in that bucket.
func percentile(snap []int64, total, target int64) (time.Duration, int64) {
	var cum int64
	for i, c := range snap {
		if c == 0 {
			continue
		}
		prevCum := cum
		cum += c
		if cum < target {
			continue
		}
		var lo, hi int64
		if i == 0 {
			lo = 0
		} else {
			lo = windowHistBucketsNs[i-1]
		}
		if i < len(windowHistBucketsNs) {
			hi = windowHistBucketsNs[i]
		} else {
			hi = windowHistBucketsNs[len(windowHistBucketsNs)-1] * 2
		}
		frac := float64(target-prevCum-1) / float64(c)
		if frac < 0 {
			frac = 0
		}
		return time.Duration(lo + int64(frac*float64(hi-lo))), c
	}
	return 0, 0
}
