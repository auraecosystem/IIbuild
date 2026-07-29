// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// runReport prints a before/after comparison of two results directories,
// ready to paste into a commit message.
func runReport(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: sitc-bench report <resultsDirA> <resultsDirB>")
	}
	a, err := loadSummary(args[0])
	if err != nil {
		return err
	}
	b, err := loadSummary(args[1])
	if err != nil {
		return err
	}
	if a.Scenario != b.Scenario {
		fmt.Printf("warning: comparing different scenarios (%s vs %s)\n", a.Scenario, b.Scenario)
	}

	fmt.Printf("scenario %s: %s (%s) vs %s (%s)\n", a.Scenario,
		filepath.Base(args[0]), short(a.Meta["repo_sha"]),
		filepath.Base(args[1]), short(b.Meta["repo_sha"]))
	fmt.Printf("%-14s %12s %12s %9s\n", "phase", "before", "after", "delta")
	bPhases := make(map[string]phaseResult, len(b.Phases))
	for _, p := range b.Phases {
		bPhases[p.Name] = p
	}
	for _, pa := range a.Phases {
		pb, ok := bPhases[pa.Name]
		if !ok {
			fmt.Printf("%-14s %11.2fs %12s\n", pa.Name, pa.WallS, "-")
			continue
		}
		fmt.Printf("%-14s %11.2fs %11.2fs %+8.1f%%\n", pa.Name, pa.WallS, pb.WallS, delta(pa.WallS, pb.WallS))
	}
	fmt.Printf("%-14s %11.2fs %11.2fs %+8.1f%%\n", "total", a.TotalWall, b.TotalWall, delta(a.TotalWall, b.TotalWall))
	return nil
}

func loadSummary(dir string) (*runSummary, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		return nil, err
	}
	var s runSummary
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", dir, err)
	}
	return &s, nil
}

func delta(before, after float64) float64 {
	if before == 0 {
		return 0
	}
	return (after - before) / before * 100
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
