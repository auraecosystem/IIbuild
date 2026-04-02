// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectWorkspace_Chromium(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "build", "config", "siso")
	if err := os.MkdirAll(marker, 0755); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "out", "Default")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}

	gotRoot, gotProject := detectWorkspace(t.Context(), subdir)
	if gotRoot != root {
		t.Errorf("detectWorkspace(%q) root = %q, want %q", subdir, gotRoot, root)
	}
	if got, want := gotProject, Chromium; got != want {
		t.Errorf("detectWorkspace(%q) project = %v, want %v", subdir, got, want)
	}
}

func TestDetectWorkspace_Android(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "build", "soong", "siso_config")
	if err := os.MkdirAll(marker, 0755); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "out", "Default")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}

	gotRoot, gotProject := detectWorkspace(t.Context(), subdir)
	if gotRoot != root {
		t.Errorf("detectWorkspace(%q) root = %q, want %q", subdir, gotRoot, root)
	}
	if got, want := gotProject, Android; got != want {
		t.Errorf("detectWorkspace(%q) project = %v, want %v", subdir, got, want)
	}
}

func TestDetectWorkspace_NotFound(t *testing.T) {
	dir := t.TempDir()
	gotRoot, gotProject := detectWorkspace(t.Context(), dir)
	// When not found, returns startDir and Other.
	if gotRoot != dir {
		t.Errorf("detectWorkspace(%q) root = %q, want %q", dir, gotRoot, dir)
	}
	if got, want := gotProject, Other; got != want {
		t.Errorf("detectWorkspace(%q) project = %v, want %v", dir, got, want)
	}
}

func TestDetectWorkspace_EmptyDir(t *testing.T) {
	// Empty dir uses cwd. Just verify it doesn't panic.
	detectWorkspace(t.Context(), "")
}
