// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"io/fs"
)

// refreshDirStats walks each dir on fsys and calls statFn on every
// directory entry encountered (including the root dir). Used after
// a flush of a dir output to refresh hashfs entries with the actual
// post-flush mtimes the OS assigned to each subdirectory.
//
// Returns the slice of (path, error) pairs from statFn calls that returned
// non-nil, and the walk error (if any). The caller decides what to do with
// them; the helper does not log on its own, so a stat error is surfaced rather
// than silently swallowed, and the helper stays test-friendly.
func refreshDirStats(fsys fs.FS, dir string, statFn func(path string) error) (statErrs []dirStatError, walkErr error) {
	walkErr = fs.WalkDir(fsys, dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if serr := statFn(path); serr != nil {
			statErrs = append(statErrs, dirStatError{path: path, err: serr})
		}
		return nil
	})
	return statErrs, walkErr
}

// dirStatError pairs a path with the error returned by statFn for it.
type dirStatError struct {
	path string
	err  error
}
