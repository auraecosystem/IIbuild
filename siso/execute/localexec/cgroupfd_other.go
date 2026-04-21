// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !linux

package localexec

import "os/exec"

// setCgroupFD is a no-op on non-Linux: clone3 with CLONE_INTO_CGROUP
// is Linux-specific, and cgroup.NewSession already returns
// ErrUnavailable on other platforms so this is never called with a
// valid fd.
func setCgroupFD(_ *exec.Cmd, _ int) {}
