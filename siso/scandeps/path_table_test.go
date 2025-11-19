// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"fmt"
	"testing"
)

func TestNewPathTable(t *testing.T) {
	pt := NewPathTable()
	_, err := pt.Path(0)
	if err == nil {
		t.Fatalf("Expected error for index 0 on a new table, but got none")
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

	// 1. Add a new path and verify its index and retrieval.
	path1 := "path/to/file1.h"
	wantIdx1 := uint16(0)
	gotIdx1, err := pt.Index(path1)
	if err != nil {
		t.Fatalf("Index(%q) failed: %v", path1, err)
	}
	if gotIdx1 != wantIdx1 {
		t.Errorf("GetIndex(%q) = %d; want %d", path1, gotIdx1, wantIdx1)
	}
	gotPath1, err := pt.Path(gotIdx1)
	if err != nil {
		t.Errorf("GetPath(%d) returned error: %v; want nil", gotIdx1, err)
	}
	if gotPath1 != path1 {
		t.Errorf("GetPath(%d) = %q; want %q", gotIdx1, gotPath1, path1)
	}

	// 2. Add a second path.
	path2 := "path/to/file2.cc"
	wantIdx2 := uint16(1)
	gotIdx2, err := pt.Index(path2)
	if err != nil {
		t.Fatalf("Index(%q) failed: %v", path2, err)
	}
	if gotIdx2 != wantIdx2 {
		t.Errorf("GetIndex(%q) = %d; want %d", path2, gotIdx2, wantIdx2)
	}

	// 3. Get the first path again to ensure it returns the same index.
	gotIdx1Again, err := pt.Index(path1)
	if err != nil {
		t.Fatalf("Index(%q) again failed: %v", path1, err)
	}
	if gotIdx1Again != wantIdx1 {
		t.Errorf("GetIndex(%q) again = %d; want %d", path1, gotIdx1Again, wantIdx1)
	}

	// 4. Add an empty string path.
	path3 := ""
	wantIdx3 := uint16(2)
	gotIdx3, err := pt.Index(path3)
	if err != nil {
		t.Fatalf("Index(%q) failed: %v", path3, err)
	}
	if gotIdx3 != wantIdx3 {
		t.Errorf("GetIndex(%q) = %d; want %d", path3, gotIdx3, wantIdx3)
	}

	// 5. Test invalid indices.
	_, err = pt.Path(uint16(999))
	if err == nil {
		t.Errorf("GetPath(999) expected error, got nil")
	}

}

func TestPathTableOverflow(t *testing.T) {
	pt := NewPathTable()
	pt.idxToPath = make([]string, 1<<16)
	for i := range 1 << 16 {
		path := fmt.Sprintf("path%d", i)
		pt.idxToPath[i] = path
		pt.pathToIdx[path] = uint16(i)
	}

	_, err := pt.Index("overflow")
	if err == nil {
		t.Errorf("Expected error on overflow, but got nil")
	}
}
