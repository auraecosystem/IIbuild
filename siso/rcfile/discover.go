// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package rcfile

import (
	"os"
	"path/filepath"
)

// SystemRCPath is the default system-wide RC file path.
const SystemRCPath = "/etc/sisorc"

// UserRCFile is the RC file name in the user's home directory.
const UserRCFile = ".sisorc"

// ProjectRCFile is the RC file name at the project (exec) root.
const ProjectRCFile = ".sisorc"

// FileSource describes a single RC file to load.
type FileSource struct {
	// Path is the absolute path to the RC file.
	Path string
	// Required is true for explicitly specified RC files (--sisorc).
	// Missing required files cause an error; missing optional files are skipped.
	Required bool
}

// DiscoverFiles returns the list of RC file sources to load, in order.
// The search order is: system, project, user, explicit.
// Later files take precedence over earlier ones (via last-wins flag semantics).
func DiscoverFiles(ps PreScanResult) []FileSource {
	var files []FileSource

	if !ps.NoSystemRC {
		files = append(files, FileSource{Path: SystemRCPath, Required: false})
	}

	if !ps.NoProjectRC {
		if p := findProjectRC(ps.Dir); p != "" {
			files = append(files, FileSource{Path: p, Required: false})
		}
	}

	if !ps.NoUserRC {
		if home, err := os.UserHomeDir(); err == nil {
			files = append(files, FileSource{
				Path:     filepath.Join(home, UserRCFile),
				Required: false,
			})
		}
	}

	if ps.SisoRCPath != "" {
		p := ps.SisoRCPath
		if !filepath.IsAbs(p) {
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
		}
		files = append(files, FileSource{Path: p, Required: true})
	}

	return files
}

// findProjectRC finds the project-level .sisorc file by walking upward
// from the given directory (or cwd if empty) looking for exec root markers.
// It checks for "build/config/siso" (Chromium) and "build/soong/siso_config" (Android).
// Returns the absolute path to .sisorc if found, or empty string.
func findProjectRC(dir string) string {
	startDir := dir
	if startDir == "" || startDir == "." {
		var err error
		startDir, err = os.Getwd()
		if err != nil {
			return ""
		}
	}
	if !filepath.IsAbs(startDir) {
		var err error
		startDir, err = filepath.Abs(startDir)
		if err != nil {
			return ""
		}
	}

	markers := []string{
		"build/config/siso",
		"build/soong/siso_config",
	}

	current := startDir
	for {
		for _, marker := range markers {
			if _, err := os.Stat(filepath.Join(current, marker)); err == nil {
				rcPath := filepath.Join(current, ProjectRCFile)
				return rcPath
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			return ""
		}
		current = parent
	}
}
