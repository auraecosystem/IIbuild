// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package workspace

import (
	"path/filepath"
	"testing"
)

// TestDirMatchesOnDiskLayout pins the derivation to the names already on
// disk. A change here does not fail anywhere else: it silently orphans the
// metadata of every live workspace, so sitc delete can no longer find the
// owner record it needs to unmount them.
func TestDirMatchesOnDiskLayout(t *testing.T) {
	const home = "/home/user"
	if got, want := Dir(home, "/home/user/chromium/src"),
		filepath.Join(home, ".siso", "workspace", "ws-513af7d35216ed9a"); got != want {
		t.Errorf("Dir = %q, want %q", got, want)
	}
}

// TestDirIgnoresPathSpelling checks that callers spelling the same mount
// differently still land on one workspace. sitc clone cleans the path it is
// given, so anything deriving the directory has to clean it the same way.
func TestDirIgnoresPathSpelling(t *testing.T) {
	const home = "/home/user"
	want := Dir(home, "/ws/src")
	for _, dest := range []string{"/ws/src/", "/ws//src", "/ws/./src", "/ws/other/../src"} {
		if got := Dir(home, dest); got != want {
			t.Errorf("Dir(%q) = %q, want %q", dest, got, want)
		}
	}
}
