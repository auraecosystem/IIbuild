// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package fusesandbox provides a FUSE-based passthrough filesystem that
// records file accesses for build dependency validation.
package fusesandbox

import (
	"sort"
	"strings"
	"sync"
)

// AccessRecorder collects the set of file paths opened during a single
// action execution. It is safe for concurrent use.
type AccessRecorder struct {
	mu    sync.Mutex
	paths map[string]struct{}
}

// NewAccessRecorder creates a new AccessRecorder.
func NewAccessRecorder() *AccessRecorder {
	return &AccessRecorder{
		paths: make(map[string]struct{}),
	}
}

// Record adds a file path to the set of observed accesses.
// The path should be workspace-relative with forward slashes.
func (r *AccessRecorder) Record(path string) {
	r.mu.Lock()
	r.paths[strings.ReplaceAll(path, "\\", "/")] = struct{}{}
	r.mu.Unlock()
}

// ObservedPaths returns a sorted, deduplicated list of all file paths
// that were opened.
func (r *AccessRecorder) ObservedPaths() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	paths := make([]string, 0, len(r.paths))
	for p := range r.paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}
