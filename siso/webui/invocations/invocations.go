// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package invocations

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"go.chromium.org/build/siso/build"
)

// FieldAggregate aggregates counts based off a key.
// Used for grouping rules and actions by name.
type FieldAggregate struct {
	Key   string
	Count int
}

// BuildMetrics represents data for a single build revision.
// (Exported fields are accessible from Go templates.)
type BuildMetrics struct {
	Mtime         time.Time
	Rev           string
	BuildDuration build.IntervalMetric
	LastStepID    string
	RuleCounts    []FieldAggregate
	ActionCounts  []FieldAggregate
	// buildMetrics contains build.StepMetric related to overall build e.g. regenerate ninja files.
	buildMetrics []*build.StepMetric
	// StepMetrics contains build.StepMetric related to ninja executions.
	StepMetrics []*build.StepMetric
	// StepByStepID keys step ID to *build.StepMetric for faster lookup.
	StepByStepID map[string]*build.StepMetric
	// StepByOutput keys output to *build.StepMetric for faster lookup.
	StepByOutput map[string]*build.StepMetric
}

// LoadBuildMetrics loads and parses a siso_metrics.json file into a [BuildMetrics] struct.
func LoadBuildMetrics(metricsPath string) (*BuildMetrics, error) {
	f, err := os.Open(metricsPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read metrics: %w", err)
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to stat metrics: %w", err)
	}

	metricsData := &BuildMetrics{
		Mtime:        stat.ModTime(),
		buildMetrics: []*build.StepMetric{},
		StepMetrics:  []*build.StepMetric{},
		StepByStepID: make(map[string]*build.StepMetric),
		StepByOutput: make(map[string]*build.StepMetric),
		RuleCounts:   []FieldAggregate{},
		ActionCounts: []FieldAggregate{},
	}

	d := json.NewDecoder(f)
	for {
		var m build.StepMetric
		err := d.Decode(&m)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse error in %s:%d: %w", metricsPath, d.InputOffset(), err)
		}
		if m.BuildID != "" {
			metricsData.buildMetrics = append(metricsData.buildMetrics, &m)
			// The last build metric found has the actual build duration.
			metricsData.BuildDuration = m.Duration
		} else if m.StepID != "" {
			metricsData.StepMetrics = append(metricsData.StepMetrics, &m)
			metricsData.StepByStepID[m.StepID] = &m
			metricsData.StepByOutput[m.Output()] = &m
			metricsData.LastStepID = m.StepID
		} else {
			return nil, fmt.Errorf("unexpected metric found %v", m)
		}
	}

	if len(metricsData.buildMetrics) == 0 || metricsData.buildMetrics[0].BuildID == "" {
		return nil, fmt.Errorf("need at least one build_id in %s", metricsPath)
	}
	metricsData.Rev = metricsData.buildMetrics[0].BuildID

	actionCounts := make(map[string]int)
	for _, metric := range metricsData.StepMetrics {
		if metric.Action != "" {
			actionCounts[metric.Action]++
		}
	}
	// TODO(b/349287453): use maps.Keys once go 1.23
	for action := range actionCounts {
		metricsData.ActionCounts = append(metricsData.ActionCounts, FieldAggregate{
			Key:   action,
			Count: actionCounts[action],
		})
	}
	slices.SortFunc(metricsData.ActionCounts, func(a, b FieldAggregate) int {
		return cmp.Compare(b.Count, a.Count)
	})

	ruleCounts := make(map[string]int)
	for _, metric := range metricsData.StepMetrics {
		if metric.Rule != "" {
			ruleCounts[metric.Rule]++
		}
	}
	// TODO(b/349287453): use maps.Keys once go 1.23
	for rule := range ruleCounts {
		metricsData.RuleCounts = append(metricsData.RuleCounts, FieldAggregate{
			Key:   rule,
			Count: ruleCounts[rule],
		})
	}
	slices.SortFunc(metricsData.RuleCounts, func(a, b FieldAggregate) int {
		return cmp.Compare(b.Count, a.Count)
	})

	return metricsData, nil
}
