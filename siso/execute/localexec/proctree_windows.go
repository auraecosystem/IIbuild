// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build windows

package localexec

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"go.chromium.org/build/siso/o11y/clog"
)

// Windows has no process groups in the unix sense; descendants of a cancelled
// action are not tracked (Job Objects would be the equivalent, a possible
// follow-up). These hooks preserve the previous direct-child-only behavior.

// waitDelay bounds how long exec.Cmd.Wait stays blocked on the action's
// stdout/stderr pipes after the action itself exited, i.e. when a leaked
// background child inherited and still holds them.
const waitDelay = 2 * time.Second

func setProcGroup(c *exec.Cmd) {}

// cancelGroup kills the direct child only. Go doesn't send signals on
// Windows; the child may receive CTRL_C_EVENT or CTRL_BREAK_EVENT on console
// process groups (https://github.com/golang/go/issues/6720).
func cancelGroup(ctx context.Context, c *exec.Cmd) error {
	if c.Process == nil {
		clog.Warningf(ctx, "cancel before process start?")
		return errors.New("cancel on not-started process")
	}
	err := c.Process.Kill()
	clog.Warningf(ctx, "send kill to pid=%d: %v", c.Process.Pid, err)
	return err
}

func reapGroup(ctx context.Context, pgid int) {}
