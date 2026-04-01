// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package rcfile

import (
	"errors"
	"fmt"
	"io/fs"
)

// Load discovers, parses, and returns the combined RC configuration.
// Non-required files (system, project, user) that don't exist are silently
// skipped. Required files (from --sisorc) that don't exist cause an error.
func Load(ps PreScanResult) (*Config, error) {
	sources := DiscoverFiles(ps)
	var allEntries []Entry

	for _, src := range sources {
		entries, err := ParseFile(src.Path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && !src.Required {
				continue
			}
			if src.Required {
				return nil, fmt.Errorf("reading RC file %s: %w", src.Path, err)
			}
			continue
		}
		allEntries = append(allEntries, entries...)
	}

	return NewConfig(allEntries), nil
}
