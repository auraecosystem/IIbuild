// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package rpcstats

import (
	"testing"
	"time"
)

func TestSizeBucketIndex(t *testing.T) {
	tests := []struct {
		n    int64
		want int
	}{
		{0, 0},
		{1023, 0},
		{1024, 1},
		{4 << 10, 2},
		{16 << 10, 3},
		{64 << 10, 4},
		{256 << 10, 5},
		{1 << 20, 6},
		{4 << 20, 7},
		{16 << 20, 8},
		{64 << 20, 9},
		{256 << 20, 10}, // overflow bucket
		{1 << 30, 10},
	}
	for _, tc := range tests {
		got := sizeBucketIndex(tc.n)
		if got != tc.want {
			t.Errorf("sizeBucketIndex(%d) = %d, want %d", tc.n, got, tc.want)
		}
	}
}

func TestRateBucketIndex(t *testing.T) {
	tests := []struct {
		bps  int64
		want int
	}{
		{0, 0},
		{1<<20 - 1, 0},
		{1 << 20, 1},
		{4 << 20, 2},
		{16 << 20, 3},
		{64 << 20, 4},
		{256 << 20, 5},
		{1 << 30, 6}, // overflow
	}
	for _, tc := range tests {
		got := rateBucketIndex(tc.bps)
		if got != tc.want {
			t.Errorf("rateBucketIndex(%d) = %d, want %d", tc.bps, got, tc.want)
		}
	}
}

func TestLatencyBucketIndexIdentity(t *testing.T) {
	// latencyBucketIndex is used by both LatencyHist.Observe and the
	// joint sizeXLat matrix; make sure both agree on bucket boundaries.
	var h LatencyHist
	h.Observe(123 * time.Millisecond)
	want := latencyBucketIndex(123 * time.Millisecond)
	if h.counts[want] != 1 {
		t.Errorf("LatencyHist.Observe put sample in wrong bucket; counts = %v, want bucket %d set", h.counts, want)
	}
}

func TestSizeAndRateHistObserve(t *testing.T) {
	var sz SizeHist
	var rt RateHist
	sz.Observe(2 << 20) // 2 MiB -> "1-4MB"
	rt.Observe(50 << 20) // 50 MB/s -> "16-64MB/s"
	if sz.Total() != 1 || rt.Total() != 1 {
		t.Fatalf("Total not updated: sz=%d rt=%d", sz.Total(), rt.Total())
	}
	if sz.counts[6] != 1 {
		t.Errorf("SizeHist bucket 6 expected 1; counts=%v", sz.counts)
	}
	if rt.counts[3] != 1 {
		t.Errorf("RateHist bucket 3 expected 1; counts=%v", rt.counts)
	}
}
