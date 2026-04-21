// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build linux

package localexec

import (
	"os/exec"
	"syscall"
)

// setCgroupFD wires fd into the command's SysProcAttr so the child is
// created directly in that cgroup via clone3(CLONE_INTO_CGROUP).
func setCgroupFD(c *exec.Cmd, fd int) {
	if fd < 0 {
		return
	}
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.UseCgroupFD = true
	c.SysProcAttr.CgroupFD = fd
}
