// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build linux

package spawnhelper

import (
	"fmt"
	"os"
	"strconv"
)

// applyOOMScoreAdj sets the child's oom_score_adj so the OOM killer prefers
// memory-heavy local actions (e.g. linking). Best-effort; failures are logged
// to the helper's stderr (which is Siso's stderr).
func applyOOMScoreAdj(pid, score int) {
	err := os.WriteFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid), strconv.AppendInt(nil, int64(score), 10), 0644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "spawn-helper: set %d/oom_score_adj %d: %v\n", pid, score, err)
	}
}
