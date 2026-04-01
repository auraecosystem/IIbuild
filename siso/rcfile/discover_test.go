// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package rcfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverFiles_Defaults(t *testing.T) {
	files := DiscoverFiles(PreScanResult{})

	// Should include system and user (project depends on cwd).
	var hasSystem, hasUser bool
	for _, f := range files {
		if f.Path == SystemRCPath {
			hasSystem = true
			if f.Required {
				t.Error("system RC should not be required")
			}
		}
		home, err := os.UserHomeDir()
		if err == nil && f.Path == filepath.Join(home, UserRCFile) {
			hasUser = true
			if f.Required {
				t.Error("user RC should not be required")
			}
		}
	}
	if !hasSystem {
		t.Error("system RC not found in default discovery")
	}
	if !hasUser {
		t.Error("user RC not found in default discovery")
	}
}

func TestDiscoverFiles_NoSystemRC(t *testing.T) {
	files := DiscoverFiles(PreScanResult{NoSystemRC: true})
	for _, f := range files {
		if f.Path == SystemRCPath {
			t.Error("system RC should be excluded with NoSystemRC")
		}
	}
}

func TestDiscoverFiles_NoUserRC(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home dir")
	}
	files := DiscoverFiles(PreScanResult{NoUserRC: true})
	for _, f := range files {
		if f.Path == filepath.Join(home, UserRCFile) {
			t.Error("user RC should be excluded with NoUserRC")
		}
	}
}

func TestDiscoverFiles_ExplicitPath(t *testing.T) {
	files := DiscoverFiles(PreScanResult{
		NoSystemRC:  true,
		NoUserRC:    true,
		NoProjectRC: true,
		SisoRCPath:  "/custom/my.rc",
	})

	if len(files) != 1 {
		t.Fatalf("got %d files, want 1", len(files))
	}
	if !files[0].Required {
		t.Errorf("explicit RC %q should be required", files[0].Path)
	}
}

func TestDiscoverFiles_Order(t *testing.T) {
	// With all sources disabled except explicit, verify order.
	files := DiscoverFiles(PreScanResult{
		NoSystemRC:  false,
		NoUserRC:    false,
		NoProjectRC: true,
		SisoRCPath:  "/explicit.rc",
	})

	// System should come first, user before explicit.
	var systemIdx, userIdx, explicitIdx int
	for i, f := range files {
		if f.Path == SystemRCPath {
			systemIdx = i
		}
		home, _ := os.UserHomeDir()
		if f.Path == filepath.Join(home, UserRCFile) {
			userIdx = i
		}
		if f.Path == "/explicit.rc" {
			explicitIdx = i
		}
	}
	if systemIdx > userIdx {
		t.Error("system should come before user")
	}
	if userIdx > explicitIdx {
		t.Error("user should come before explicit")
	}
}

func TestFindProjectRC(t *testing.T) {
	// Create a temp directory structure with an exec root marker.
	root := t.TempDir()
	marker := filepath.Join(root, "build", "config", "siso")
	if err := os.MkdirAll(marker, 0755); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "out", "Default")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}

	got := findProjectRC(subdir)
	want := filepath.Join(root, ProjectRCFile)
	if got != want {
		t.Errorf("findProjectRC(%q) = %q, want %q", subdir, got, want)
	}
}

func TestFindProjectRC_Android(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "build", "soong", "siso_config")
	if err := os.MkdirAll(marker, 0755); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "out", "Default")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}

	got := findProjectRC(subdir)
	want := filepath.Join(root, ProjectRCFile)
	if got != want {
		t.Errorf("findProjectRC(%q) = %q, want %q", subdir, got, want)
	}
}

func TestFindProjectRC_NotFound(t *testing.T) {
	// A directory with no exec root markers.
	dir := t.TempDir()
	got := findProjectRC(dir)
	if got != "" {
		t.Errorf("findProjectRC(%q) = %q, want empty", dir, got)
	}
}

func TestFindProjectRC_EmptyDir(t *testing.T) {
	// Empty dir should use cwd; result depends on cwd having markers or not.
	// Just verify it doesn't panic.
	_ = findProjectRC("")
}
