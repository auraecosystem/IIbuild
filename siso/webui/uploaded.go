// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package webui

import (
	"fmt"
	"iter"
	"slices"
	"sync"

	"go.chromium.org/build/siso/webui/invocation"
)

type metricsFileProvider struct {
	mu    sync.Mutex
	files map[string]metricsFileInfo
}

func makeMetricsFileProvider() metricsFileProvider {
	return metricsFileProvider{
		files: make(map[string]metricsFileInfo),
	}
}

// Get loads metrics from the provided file.
func (u *metricsFileProvider) Get(metricsPath string) (invocation.Group[*buildMetrics], error) {
	metrics, err := loadBuildMetrics(metricsPath)
	if err != nil {
		return metricsFileInfo{}, fmt.Errorf("failed to import metrics from %q: %w", metricsPath, err)
	}
	u.mu.Lock()
	u.files[metricsPath] = metricsFileInfo{metrics: metrics}
	u.mu.Unlock()
	return u.files[metricsPath], nil
}

// Invalidate drops the file from the loaded metrics.
func (u *metricsFileProvider) Invalidate(metricsPath string) {
	delete(u.files, metricsPath)
}

type metricsFileInfo struct {
	path    string
	metrics *buildMetrics
}

func (m metricsFileInfo) Get(id string) *buildMetrics {
	return m.metrics
}

func (m metricsFileInfo) All() iter.Seq[*buildMetrics] {
	return slices.Values([]*buildMetrics{m.metrics})
}

func (m metricsFileInfo) Latest() *buildMetrics {
	return m.metrics
}
