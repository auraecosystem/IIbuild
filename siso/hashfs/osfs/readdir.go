// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package osfs

import (
	"io/fs"
	"time"
)

// DirEntryInfo carries the per-entry attributes returned from a bulk
// directory read. It is the minimum set required by hashfs to populate
// an entry without a follow-up Lstat.
type DirEntryInfo struct {
	Name    string
	Mode    fs.FileMode
	Size    int64
	ModTime time.Time
}
