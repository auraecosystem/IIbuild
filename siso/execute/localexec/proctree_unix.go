// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"

	"go.chromium.org/build/siso/o11y/clog"
)

// Process-tree management for local actions, modeled on Bazel's
// process-wrapper (src/main/tools in the Bazel tree): each non-console action
// runs as the leader of its own process group, cancellation signals the whole
// group, and runOnce only returns once every group member has disappeared, so
// a cancelled action can't keep modifying its outputs from a surviving
// grandchild. A descendant that calls setsid() still escapes the group; PID
// namespaces would be needed to contain that (possible follow-up).
//
// Timing invariants:
//   - killDelay + groupExitTimeout must stay well under spawn_client.go's
//     cancelGrace (10s), so the helper's reply to a cancelled action always
//     arrives before the client gives up on it.
//   - waitDelay < groupExitTimeout: the pipes give up before the group reap
//     does, so a leaked pipe holder is reaped by the same runOnce call.
const (
	// killDelay is the grace between SIGTERM and SIGKILL to the action's
	// process group on cancellation.
	killDelay = 1 * time.Second
	// waitDelay bounds how long exec.Cmd.Wait stays blocked on the action's
	// stdout/stderr pipes after the action itself exited, i.e. when a leaked
	// background child inherited and still holds them.
	waitDelay = 2 * time.Second
	// groupExitTimeout bounds the wait for the action's process group to
	// become empty after Wait returned.
	groupExitTimeout = 5 * time.Second
)

// setProcGroup makes the action a process group leader (pgid == pid). The Go
// runtime applies Setpgid between fork and exec, so there is no window where
// the action could spawn a child outside the group. Not used for console
// actions: they must stay in siso's foreground group or reading the terminal
// would stop them with SIGTTIN.
func setProcGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// cancelGroup is the exec.Cmd.Cancel implementation for actions started with
// setProcGroup. It SIGTERMs the whole process group so the action can clean
// up (e.g. remove temp files), polls the group for up to killDelay, then
// SIGKILLs it. exec.Cmd.Wait doesn't return until Cancel does, so we poll the
// group itself (empty == ESRCH), not the Cmd; for a well-behaved action that
// dies on SIGTERM this returns in ~10ms, where the previous implementation
// always slept a full second before Wait could return.
func cancelGroup(ctx context.Context, c *exec.Cmd) error {
	if c.Process == nil {
		clog.Warningf(ctx, "cancel before process start?")
		return errors.New("cancel on not-started process")
	}
	pgid := c.Process.Pid
	err := syscall.Kill(-pgid, syscall.SIGTERM)
	clog.Warningf(ctx, "send SIGTERM to pgid=%d: %v", pgid, err)
	for deadline := time.Now().Add(killDelay); time.Now().Before(deadline); {
		if syscall.Kill(-pgid, 0) == syscall.ESRCH {
			return os.ErrProcessDone
		}
		time.Sleep(10 * time.Millisecond)
	}
	err = syscall.Kill(-pgid, syscall.SIGKILL)
	clog.Warningf(ctx, "send SIGKILL to pgid=%d: %v", pgid, err)
	if errors.Is(err, syscall.ESRCH) {
		// The group emptied between the last poll and the kill.
		return os.ErrProcessDone
	}
	return err
}

// reapGroup runs after Wait returned on every path where the action started:
// it SIGKILLs the action's process group (cleaning up background children the
// action may have leaked even on a successful exit) and polls until the group
// has no members left (kill(-pgid, 0) fails with ESRCH; orphaned descendants
// are reparented to init/launchd, which reaps them). Like Bazel's darwin
// process-wrapper it re-sends SIGKILL each round in case the group gained
// members between signal and check. Gives up with a warning after
// groupExitTimeout rather than wedging the action (e.g. a descendant stuck in
// an uninterruptible state).
func reapGroup(ctx context.Context, pgid int) {
	for deadline := time.Now().Add(groupExitTimeout); ; {
		if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
			// ESRCH: group empty. EPERM would mean the pgid was recycled by
			// another user's process group; either way nothing of ours is left.
			return
		}
		if time.Now().After(deadline) {
			clog.Warningf(ctx, "process group %d still has members after %s; giving up", pgid, groupExitTimeout)
			return
		}
		time.Sleep(time.Millisecond)
	}
}
