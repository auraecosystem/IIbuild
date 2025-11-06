// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"testing"
)

func TestNewPathTable(t *testing.T) {
	pt := NewPathTable()
	if pt == nil {
		t.Fatal("NewPathTable returned nil")
	}
	_, err := pt.GetPath(0)
	if err == nil {
		t.Error("Expected error for index 0 on a new table, but got none")
	}
	if len(pt.pathToIdx) != 0 {
		t.Errorf("Expected pathToIdx to be empty, got %d entries", len(pt.pathToIdx))
	}
	if len(pt.idxToPath) != 0 {
		t.Errorf("Expected idxToPath to be empty, got %d", len(pt.idxToPath))
	}
}

func TestGetIndexAndGetPath(t *testing.T) {
	pt := NewPathTable()

	tests := []struct {
		name       string
		path       string
		wantIdx    int
		wantPath   string
		wantErr    bool
		setup      func(*testing.T, *PathTable) // Optional setup for specific test cases
		checkAfter func(*testing.T, *PathTable) // Optional check after GetIndex
	}{
		{
			name:     "Add first path",
			path:     "path/to/file1.h",
			wantIdx:  0,
			wantPath: "path/to/file1.h",
		},
		{
			name:     "Add second path",
			path:     "path/to/file2.cc",
			wantIdx:  1,
			wantPath: "path/to/file2.cc",
		},
		{
			name:     "Get existing path",
			path:     "path/to/file1.h",
			wantIdx:  0,
			wantPath: "path/to/file1.h",
		},
		{
			name:     "Add empty string path",
			path:     "",
			wantIdx:  2,
			wantPath: "",
		},
		{
			name:     "Invalid index high",
			path:     "", // Not used for GetIndex, but for GetPath check
			wantIdx:  999,
			wantPath: "",
			wantErr:  true,
			setup: func(t *testing.T, pt *PathTable) {
				// Ensure some paths exist before testing high invalid index
				pt.GetIndex("dummy/path.h")
			},
			checkAfter: func(t *testing.T, pt *PathTable) {
				_, err := pt.GetPath(999)
				if err == nil {
					t.Errorf("Expected error for invalid index 999, got nil")
				}
			},
		},
		{
			name:     "Invalid index negative",
			path:     "", // Not used for GetIndex, but for GetPath check
			wantIdx:  -1,
			wantPath: "",
			wantErr:  true,
			checkAfter: func(t *testing.T, pt *PathTable) {
				_, err := pt.GetPath(-1)
				if err == nil {
					t.Errorf("Expected error for negative index -1, got nil")
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup(t, pt)
			}

			if !tc.wantErr {
				// Test GetIndex
				gotIdx := pt.GetIndex(tc.path)
				if gotIdx != tc.wantIdx {
					t.Errorf("GetIndex(%q) = %d; want %d", tc.path, gotIdx, tc.wantIdx)
				}

				// Test GetPath
				gotPath, err := pt.GetPath(gotIdx)
				if err != nil {
					t.Errorf("GetPath(%d) returned error: %v; want nil", gotIdx, err)
				}
				if gotPath != tc.wantPath {
					t.Errorf("GetPath(%d) = %q; want %q", gotIdx, gotPath, tc.wantPath)
				}
			} else {
				// For error cases, we only test GetPath directly
				_, err := pt.GetPath(tc.wantIdx)
				if err == nil {
					t.Errorf("GetPath(%d) expected error, got nil", tc.wantIdx)
				}
			}

			if tc.checkAfter != nil {
				tc.checkAfter(t, pt)
			}
		})
	}
}
