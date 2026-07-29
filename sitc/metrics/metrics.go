// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package metrics collects per-operation counters and latency histograms
// for the sitc-vfs daemon.
package metrics

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"go.chromium.org/build/sitc/internal/logf"
)

// Op collects counters for one operation type.
type Op struct {
	Count            uint64 `json:"count"`
	TotalTimeNs      uint64 `json:"total_time_ns"`
	MaxTimeNs        uint64 `json:"max_time_ns"`
	TotalBytes       uint64 `json:"total_bytes,omitempty"` // omitted if 0 (e.g. for Lookup)
	BucketUnder1ms   uint64 `json:"bucket_under_1ms"`
	BucketUnder10ms  uint64 `json:"bucket_under_10ms"`
	BucketUnder100ms uint64 `json:"bucket_under_100ms"`
	BucketOver100ms  uint64 `json:"bucket_over_100ms"`
}

// Metrics collects counters for all operation types of the VFS.
type Metrics struct {
	mu sync.Mutex

	// FUSE operations.
	Lookup   Op `json:"lookup"`
	Getattr  Op `json:"getattr"`
	Getxattr Op `json:"getxattr"`
	Open     Op `json:"open"`
	Read     Op `json:"read"`
	Write    Op `json:"write"`
	Readdir  Op `json:"readdir"`

	// Internal operations.
	ComputeDigest Op `json:"compute_digest"`
	CASFetch      Op `json:"cas_fetch"`
	CASBatchRead  Op `json:"cas_batch_read"`
	TreePrefetch  Op `json:"tree_prefetch"`
	LocalCopyUp   Op `json:"local_copy_up"`
}

// New returns an empty Metrics.
func New() *Metrics {
	return &Metrics{}
}

// Record adds one sample for the named operation.
func (m *Metrics) Record(op string, duration time.Duration, bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var om *Op
	switch op {
	case "lookup":
		om = &m.Lookup
	case "getattr":
		om = &m.Getattr
	case "getxattr":
		om = &m.Getxattr
	case "open":
		om = &m.Open
	case "read":
		om = &m.Read
	case "write":
		om = &m.Write
	case "readdir":
		om = &m.Readdir
	case "compute_digest":
		om = &m.ComputeDigest
	case "cas_fetch":
		om = &m.CASFetch
	case "cas_batch_read":
		om = &m.CASBatchRead
	case "tree_prefetch":
		om = &m.TreePrefetch
	case "local_copy_up":
		om = &m.LocalCopyUp
	default:
		return
	}

	om.Count++
	ns := uint64(duration.Nanoseconds())
	om.TotalTimeNs += ns
	if ns > om.MaxTimeNs {
		om.MaxTimeNs = ns
	}
	if bytes > 0 {
		om.TotalBytes += uint64(bytes)
	}

	ms := duration.Milliseconds()
	if ms < 1 {
		om.BucketUnder1ms++
	} else if ms < 10 {
		om.BucketUnder10ms++
	} else if ms < 100 {
		om.BucketUnder100ms++
	} else {
		om.BucketOver100ms++
	}
}

// JSON returns a consistent snapshot of the metrics as indented JSON.
func (m *Metrics) JSON() ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return json.MarshalIndent(m, "", "  ")
}

// DumpToLog writes a human-readable summary to the log.
func (m *Metrics) DumpToLog() {
	m.mu.Lock()
	defer m.mu.Unlock()

	logf.Infof("=== sitc-vfs Final Performance Metrics ===")
	dumpOp := func(name string, om Op) {
		if om.Count == 0 {
			return
		}
		avgMs := float64(om.TotalTimeNs) / float64(om.Count) / 1e6
		maxMs := float64(om.MaxTimeNs) / 1e6

		bytesStr := ""
		if om.TotalBytes > 0 {
			mb := float64(om.TotalBytes) / (1024 * 1024)
			var mbps float64
			if om.TotalTimeNs > 0 {
				mbps = mb / (float64(om.TotalTimeNs) / 1e9)
			}
			bytesStr = fmt.Sprintf(" | volume=%.2fMB speed=%.2fMB/s", mb, mbps)
		}

		logf.Infof("  %-15s: count=%-8d avg=%.2fms max=%.2fms%s | <1ms:%-6d <10ms:%-6d <100ms:%-6d >100ms:%-6d",
			name, om.Count, avgMs, maxMs, bytesStr,
			om.BucketUnder1ms, om.BucketUnder10ms, om.BucketUnder100ms, om.BucketOver100ms)
	}

	dumpOp("FUSE Lookup", m.Lookup)
	dumpOp("FUSE Getattr", m.Getattr)
	dumpOp("FUSE Getxattr", m.Getxattr)
	dumpOp("FUSE Open", m.Open)
	dumpOp("FUSE Read", m.Read)
	dumpOp("FUSE Write", m.Write)
	dumpOp("FUSE Readdir", m.Readdir)
	dumpOp("Internal Hash", m.ComputeDigest)
	dumpOp("CAS Fetch", m.CASFetch)
	dumpOp("CAS Batch Read", m.CASBatchRead)
	dumpOp("Tree Prefetch", m.TreePrefetch)
	dumpOp("Local Copy-Up", m.LocalCopyUp)
	logf.Infof("==========================================")
}
