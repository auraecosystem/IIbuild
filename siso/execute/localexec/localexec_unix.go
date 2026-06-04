// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"errors"
	"os/exec"
	"syscall"
)

func prepareCmd(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

func killProcessGroup(c *exec.Cmd) error {
	if c.Process == nil || c.Process.Pid <= 1 {
		return nil
	}
	pgid, err := syscall.Getpgid(c.Process.Pid)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	if pgid != c.Process.Pid {
		return c.Process.Kill()
	}
	return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
}

func interruptProcessGroup(c *exec.Cmd) error {
	if c.Process == nil || c.Process.Pid <= 1 {
		return nil
	}
	pgid, err := syscall.Getpgid(c.Process.Pid)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	if pgid != c.Process.Pid {
		return c.Process.Signal(syscall.SIGINT)
	}
	return syscall.Kill(-c.Process.Pid, syscall.SIGINT)
}
