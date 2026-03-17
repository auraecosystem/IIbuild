// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"context"
	"io/fs"
	"path/filepath"
)

// ScanDir recursively walks root and sends all file paths to results.
// It skips .git directories.
func ScanDir(ctx context.Context, root string, results chan<- string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		if !d.IsDir() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case results <- path:
			}
		}
		return nil
	})
}
