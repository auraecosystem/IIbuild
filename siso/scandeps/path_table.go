// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"fmt"
)

// PathTable manages the mapping between path strings and unique integer indices.
// It uses uint16 for indices to save memory, as the number of unique paths
// in a single compilation is not expected to exceed 65535.
// It is NOT designed to be thread-safe.
type PathTable struct {
	pathToIdx map[string]uint16
	idxToPath []string
}

// NewPathTable creates and returns a new, empty PathTable.
func NewPathTable() *PathTable {
	return &PathTable{
		pathToIdx: make(map[string]uint16),
	}
}

// GetIndex returns the unique integer index for a given path string.
// If the path is new, it assigns a new index and stores the mapping.
func (pt *PathTable) Index(path string) (uint16, error) {
	idx, ok := pt.pathToIdx[path]
	if ok {
		return idx, nil
	}
	if len(pt.idxToPath) >= (1 << 16) {
		return 0, fmt.Errorf("path table overflow")
	}
	idx = uint16(len(pt.idxToPath))
	pt.pathToIdx[path] = idx
	pt.idxToPath = append(pt.idxToPath, path)
	return idx, nil
}

// GetPath returns the path string for a given integer index.
// It returns an error if the index is invalid.
func (pt *PathTable) Path(idx uint16) (string, error) {
	if int(idx) >= len(pt.idxToPath) {
		return "", fmt.Errorf("invalid path index %d", idx)
	}
	return pt.idxToPath[idx], nil
}
