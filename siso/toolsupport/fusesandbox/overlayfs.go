// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fusesandbox

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OverlayDirs holds the directory paths for an overlayfs mount used
// to capture writes during action execution.
type OverlayDirs struct {
	// Lower is the read-only lower directory (FUSE sandbox path).
	Lower string
	// Upper is the writable upper directory that captures writes.
	Upper string
	// Work is the overlayfs kernel scratch directory.
	Work string
}

// NewOverlayDirs creates the upper and work directories under baseDir.
// lowerDir is the FUSE sandbox path for the out dir.
func NewOverlayDirs(baseDir, lowerDir string) (*OverlayDirs, error) {
	upper := filepath.Join(baseDir, "upper")
	work := filepath.Join(baseDir, "work")
	if err := os.MkdirAll(upper, 0755); err != nil {
		return nil, fmt.Errorf("create overlay upper dir: %w", err)
	}
	if err := os.MkdirAll(work, 0755); err != nil {
		return nil, fmt.Errorf("create overlay work dir: %w", err)
	}
	return &OverlayDirs{
		Lower: lowerDir,
		Upper: upper,
		Work:  work,
	}, nil
}

// MountOptions returns the overlayfs mount options string for use in
// nsjail's MountPt.Options field.
func (o *OverlayDirs) MountOptions() string {
	return fmt.Sprintf(
		"lowerdir=%s,upperdir=%s,workdir=%s,userxattr,index=off,xino=off,volatile",
		o.Lower, o.Upper, o.Work,
	)
}

// WrittenFiles walks the upper directory and returns the list of
// files written by the action, relative to the upper dir root.
// Overlayfs whiteout files (used to represent deletions) are excluded.
func (o *OverlayDirs) WrittenFiles() ([]string, error) {
	var files []string
	err := filepath.WalkDir(o.Upper, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		// Skip overlayfs whiteout files (character device 0/0).
		if d.Type()&os.ModeCharDevice != 0 {
			return nil
		}
		// Skip overlayfs opaque directory markers.
		if d.Name() == ".wh..wh..opq" {
			return nil
		}
		// Skip overlayfs whiteout entries.
		if strings.HasPrefix(d.Name(), ".wh.") {
			return nil
		}
		rel, err := filepath.Rel(o.Upper, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return files, err
}

// Cleanup removes the upper and work directories.
func (o *OverlayDirs) Cleanup() error {
	if err := os.RemoveAll(o.Upper); err != nil {
		return err
	}
	return os.RemoveAll(o.Work)
}
