// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"io/fs"
)

// refreshDirStats walks dir on fsys, calls statFn on every directory entry
// (including the root), and returns each failing (path, error) plus the walk
// error. It does not log, leaving error handling to the caller.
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
