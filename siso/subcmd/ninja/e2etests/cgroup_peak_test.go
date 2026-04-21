// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build linux

package e2etests

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/execute/localexec/cgroup"
	"go.chromium.org/build/siso/hashfs"
)

// TestBuild_LocalCgroupPeak verifies that when cgroup v2 accounting is
// available and enabled, per-step max_rss in siso_metrics.json reflects
// the action's actual memory use (from memory.peak) rather than the
// fork/exec COW-inflated rusage ru_maxrss.
func TestBuild_LocalCgroupPeak(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()

	// Skip gracefully if the test environment doesn't have cgroup v2
	// with a delegated memory controller we can write to (common in
	// bare CI runners without systemd user sessions).
	sess, err := cgroup.NewSession(ctx)
	if err != nil {
		t.Skipf("cgroup accounting unavailable: %v", err)
	}
	_ = sess.Close()

	dir := tempDir(t)
	setupFiles(t, dir, t.Name(), nil)

	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile: ".siso_fs_state",
	})
	defer cleanup()

	opt.Cgroup = true
	var metricsBuffer syncBuffer
	opt.MetricsJSONWriter = &metricsBuffer

	_, err = ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}

	// The action allocates 5 MiB. Python3 itself adds a few MiB of
	// interpreter footprint, so a correct cgroup measurement lands
	// around 8-15 MiB. The rusage/fork-COW inflated value would be
	// dominated by the test binary's own RSS (typically 30+ MiB), so
	// a tight upper bound here distinguishes the two cases.
	const alloc = 5 * 1024 * 1024
	const lo = int64(alloc)            // strictly above the raw allocation
	const hi = int64(25 * 1024 * 1024) // below the test binary's RSS floor

	var found bool
	dec := json.NewDecoder(bytes.NewReader(metricsBuffer.buf.Bytes()))
	for dec.More() {
		var m build.StepMetric
		if err := dec.Decode(&m); err != nil {
			t.Errorf("decode %v", err)
			continue
		}
		if filepath.Base(m.Output()) != "local" {
			continue
		}
		found = true
		t.Logf("%s max_rss=%d bytes (%.1f MiB) cgroup=%t", m.Output(), m.MaxRSS, float64(m.MaxRSS)/1024/1024, m.Cgroup)
		if !m.IsLocal {
			t.Errorf("%s is_local=%t; want true", m.Output(), m.IsLocal)
		}
		if !m.Cgroup {
			t.Errorf("%s cgroup=false; want true", m.Output())
		}
		if m.MaxRSS < lo || m.MaxRSS > hi {
			t.Errorf("%s max_rss=%d; want in [%d, %d] (action allocates %d bytes; cgroup accounting should report close to that, without fork/COW inflation from the siso parent)",
				m.Output(), m.MaxRSS, lo, hi, alloc)
		}
	}
	if !found {
		t.Fatalf("no metrics for local step; buf=%q", metricsBuffer.buf.String())
	}
}
