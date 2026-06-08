// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import "strings"

// IsDirTarget returns true if the target path represents a directory.
// Directory targets are identified by a trailing slash in their path.
func IsDirTarget(path string) bool {
	return strings.HasSuffix(path, "/")
}

// DirTargetPath returns the path with any trailing slash removed.
// Use this to get a filesystem-compatible path from a directory target.
func DirTargetPath(path string) string {
	return strings.TrimSuffix(path, "/")
}
