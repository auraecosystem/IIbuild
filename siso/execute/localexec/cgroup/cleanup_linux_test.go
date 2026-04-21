// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build linux

package cgroup

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestCleanStaleSessions uses a regular temp directory as a stand-in
// for a cgroup parent. The cleanup logic only does directory ops and
// /proc/<pid> lookups, so the real cgroupfs isn't required.
func TestCleanStaleSessions(t *testing.T) {
	dir := t.TempDir()

	// Spawn a child, wait for it, and use its PID as a known-dead PID.
	cmd := exec.Command("/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	deadPID := cmd.Process.Pid

	deadDir := filepath.Join(dir, fmt.Sprintf("siso.%d", deadPID))
	mustMkdir(t, deadDir)
	// Descendant to exercise the recursive rmdir path.
	mustMkdir(t, filepath.Join(deadDir, "step-1"))

	// PID 1 (init) is always alive on Linux.
	aliveDir := filepath.Join(dir, "siso.1")
	mustMkdir(t, aliveDir)

	// A non-siso sibling must be left alone.
	otherDir := filepath.Join(dir, "something-else")
	mustMkdir(t, otherDir)

	cleanStaleSessions(dir)

	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Errorf("%s: still present (err=%v); want removed", deadDir, err)
	}
	if _, err := os.Stat(aliveDir); err != nil {
		t.Errorf("%s: %v; want still present", aliveDir, err)
	}
	if _, err := os.Stat(otherDir); err != nil {
		t.Errorf("%s: %v; want still present", otherDir, err)
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
}
