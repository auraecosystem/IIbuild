// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"testing"
)

func TestVersion(t *testing.T) {
	ver, err := version()
	if err != nil {
		t.Errorf("version() failed: %v", err)
	}
	if len(ver) == 0 {
		t.Errorf("version() returned empty version string")
	}
}
