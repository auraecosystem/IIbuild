// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"fmt"
	"unique"
)

// PathTable manages the mapping between path strings and unique integer indices.
// It is NOT designed to be thread-safe.
type PathTable struct {
	handleToIdx map[unique.Handle[string]]int
	idxToHandle []unique.Handle[string]
}

// NewPathTable creates and returns a new, empty PathTable.
func NewPathTable() *PathTable {
	return &PathTable{
		handleToIdx: make(map[unique.Handle[string]]int),
	}
}

// GetIndex returns the unique integer index for a given path string.
// If the path is new, it assigns a new index and stores the mapping.
func (pt *PathTable) GetIndex(path string) int {
	handle := unique.Make(path)

	idx, ok := pt.handleToIdx[handle]
	if ok {
		return idx
	}

	idx = len(pt.idxToHandle)
	pt.handleToIdx[handle] = idx
	pt.idxToHandle = append(pt.idxToHandle, handle)
	return idx
}

// GetPath returns the path string for a given integer index.
// It returns an error if the index is invalid.
func (pt *PathTable) GetPath(idx int) (string, error) {
	if idx < 0 || idx >= len(pt.idxToHandle) {
		return "", fmt.Errorf("invalid path index %d", idx)
	}
	handle := pt.idxToHandle[idx]
	return handle.Value(), nil
}
