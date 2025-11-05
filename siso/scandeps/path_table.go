// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"sync"
)

// PathTable manages the mapping between path strings and unique integer indices.
// It is designed to be thread-safe.
type PathTable struct {
	mu        sync.RWMutex
	pathToIdx map[string]int
	idxToPath []string
}

// NewPathTable creates and returns a new, empty PathTable.
func NewPathTable() *PathTable {
	return &PathTable{
		pathToIdx: make(map[string]int),
		idxToPath: []string{""}, // index 0 is reserved for empty string
	}
}

// GetIndex returns the unique integer index for a given path string.
// If the path is new, it assigns a new index and stores the mapping.
func (pt *PathTable) GetIndex(path string) int {
	if path == "" {
		return 0
	}
	pt.mu.RLock()
	idx, ok := pt.pathToIdx[path]
	pt.mu.RUnlock()
	if ok {
		return idx
	}

	pt.mu.Lock()
	defer pt.mu.Unlock()

	// Check again in case another goroutine added it while we were waiting for the lock.
	idx, ok = pt.pathToIdx[path]
	if ok {
		return idx
	}

	idx = len(pt.idxToPath)
	pt.pathToIdx[path] = idx
	pt.idxToPath = append(pt.idxToPath, path)
	return idx
}

// GetPath returns the path string for a given integer index.
// It returns an empty string if the index is invalid.
func (pt *PathTable) GetPath(idx int) string {
	pt.mu.RLock()
	defer pt.mu.RUnlock()

	if idx < 0 || idx >= len(pt.idxToPath) {
		return ""
	}
	return pt.idxToPath[idx]
}
