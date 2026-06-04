// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"os/exec"
	"syscall"
)

func prepareCmd(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

func killProcessGroup(c *exec.Cmd) error {
	if c.Process == nil {
		return nil
	}
	// Kill the process group by sending SIGKILL to -PID.
	return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
}

func interruptProcessGroup(c *exec.Cmd) error {
	if c.Process == nil {
		return nil
	}
	// Send SIGINT to the process group.
	return syscall.Kill(-c.Process.Pid, syscall.SIGINT)
}
