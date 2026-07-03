// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"strings"
)

// IsDirTarget and DirTargetPath remain only for the still-slash-encoded
// directory INPUT paths: inputMtime's directory detection and the targetMap key
// normalization, where a dir input arrives as "gen/" and must meet a canonical
// output key. Output targets carry their kind as a typed artifact.Artifact and no
// longer use these helpers. The helpers retire when directory inputs become
// typed (the input-side stage of the typed-dir-targets migration).

// IsDirTarget reports whether path is a directory artifact (trailing slash).
func IsDirTarget(path string) bool {
	return strings.HasSuffix(path, "/")
}

// DirTargetPath returns path with any trailing slash removed.
func DirTargetPath(path string) string {
	return strings.TrimSuffix(path, "/")
}
