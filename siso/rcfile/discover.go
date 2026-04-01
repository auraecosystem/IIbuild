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

// ProjectRCFile is the RC file name in the config repo directory.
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
		files = append(files, FileSource{Path: filepath.Join(ps.ConfigRepoDir, ProjectRCFile), Required: false})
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
