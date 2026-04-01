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
	systemIdx, userIdx, explicitIdx := -1, -1, -1
	home, _ := os.UserHomeDir()
	for i, f := range files {
		if f.Path == SystemRCPath {
			systemIdx = i
		}
		if f.Path == filepath.Join(home, UserRCFile) {
			userIdx = i
		}
		if f.Path == "/explicit.rc" {
			explicitIdx = i
		}
	}
	if systemIdx == -1 {
		t.Fatal("system RC not found")
	}
	if userIdx == -1 {
		t.Fatal("user RC not found")
	}
	if explicitIdx == -1 {
		t.Fatal("explicit RC not found")
	}
	if systemIdx > userIdx {
		t.Error("system should come before user")
	}
	if userIdx > explicitIdx {
		t.Error("user should come before explicit")
	}
}
