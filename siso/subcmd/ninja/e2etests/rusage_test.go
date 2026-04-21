// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package e2etests

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
)

// TestBuild_LocalRusage verifies that siso populates per-step rusage
// (max_rss) in siso_metrics.json for locally executed actions.
// rusage capture is Unix-only; see execute/localexec/rusage_unix.go.
func TestBuild_LocalRusage(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	setupFiles(t, dir, t.Name(), nil)

	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile: ".siso_fs_state",
	})
	defer cleanup()

	var metricsBuffer syncBuffer
	opt.MetricsJSONWriter = &metricsBuffer

	_, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}

	var found bool
	dec := json.NewDecoder(bytes.NewReader(metricsBuffer.buf.Bytes()))
	for dec.More() {
		var m build.StepMetric
		if err := dec.Decode(&m); err != nil {
			t.Errorf("decode %v", err)
			continue
		}
		if m.StepID == "" || filepath.Base(m.Output()) != "local" {
			continue
		}
		found = true
		if !m.IsLocal {
			t.Errorf("%s is_local=%t; want true", m.Output(), m.IsLocal)
		}
		if m.IsRemote {
			t.Errorf("%s is_remote=%t; want false", m.Output(), m.IsRemote)
		}
		if m.MaxRSS <= 0 {
			t.Errorf("%s max_rss=%d; want > 0", m.Output(), m.MaxRSS)
		}
		if m.Cgroup {
			t.Errorf("%s cgroup=true; want false (this test runs without a cgroup session)", m.Output())
		}
	}
	if !found {
		t.Fatalf("no metrics for local step; buf=%q", metricsBuffer.buf.String())
	}
}
