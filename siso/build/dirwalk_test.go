// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"
)

// TestRefreshDirStats_Success verifies that refreshDirStats calls
// statFn exactly once for the root dir and once for each subdir,
// and returns no errors when statFn always succeeds.
func TestRefreshDirStats_Success(t *testing.T) {
	now := time.Now()
	fsys := fstest.MapFS{
		"root":           {Mode: fs.ModeDir | 0755, ModTime: now},
		"root/a.txt":     {Data: []byte("a"), ModTime: now},
		"root/sub":       {Mode: fs.ModeDir | 0755, ModTime: now},
		"root/sub/b.txt": {Data: []byte("b"), ModTime: now},
		"root/sub/deep":  {Mode: fs.ModeDir | 0755, ModTime: now},
	}
	var visited []string
	statErrs, walkErr := refreshDirStats(fsys, "root", func(path string) error {
		visited = append(visited, path)
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walkErr=%v; want nil", walkErr)
	}
	if len(statErrs) != 0 {
		t.Errorf("statErrs=%v; want none", statErrs)
	}
	want := []string{"root", "root/sub", "root/sub/deep"}
	if len(visited) != len(want) {
		t.Fatalf("visited=%v; want %v", visited, want)
	}
	for i := range want {
		if visited[i] != want[i] {
			t.Errorf("visited[%d]=%q; want %q", i, visited[i], want[i])
		}
	}
}

// TestRefreshDirStats_StatErrorsReported verifies that statFn errors
// are returned to the caller rather than silently swallowed. The
// original inline implementation in builder.outputs() ignored both
// the FileInfo and error returned by hashFS.Stat, hiding any cache
// refresh failure.
func TestRefreshDirStats_StatErrorsReported(t *testing.T) {
	now := time.Now()
	fsys := fstest.MapFS{
		"root":           {Mode: fs.ModeDir | 0755, ModTime: now},
		"root/sub1":      {Mode: fs.ModeDir | 0755, ModTime: now},
		"root/sub1/file": {Data: []byte("x"), ModTime: now},
		"root/sub2":      {Mode: fs.ModeDir | 0755, ModTime: now},
	}
	failPath := "root/sub2"
	failErr := errors.New("simulated stat failure")
	statErrs, walkErr := refreshDirStats(fsys, "root", func(path string) error {
		if path == failPath {
			return failErr
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walkErr=%v; want nil", walkErr)
	}
	if len(statErrs) != 1 {
		t.Fatalf("statErrs len=%d; want 1: %v", len(statErrs), statErrs)
	}
	if statErrs[0].path != failPath {
		t.Errorf("statErrs[0].path=%q; want %q", statErrs[0].path, failPath)
	}
	if !errors.Is(statErrs[0].err, failErr) {
		t.Errorf("statErrs[0].err=%v; want %v", statErrs[0].err, failErr)
	}
}
