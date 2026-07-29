// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package workspace locates the metadata directory sitc keeps for a mounted
// workspace.
package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
)

// Dir returns the metadata directory for a workspace mounted at destDir. It
// holds the owner record, the upper layer and, unless the caller redirects
// it, the daemon log. The directory lives outside the mount so it survives a
// wedged FUSE connection.
//
// The name is derived from the mount path alone, so anything that knows the
// mount can compute the directory instead of searching for it. destDir must
// be absolute; callers pass the same path they gave to sitc clone.
func Dir(home, destDir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(destDir)))
	return filepath.Join(home, ".siso", "workspace", "ws-"+hex.EncodeToString(sum[:])[:16])
}
