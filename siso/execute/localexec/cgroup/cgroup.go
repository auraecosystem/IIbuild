// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package cgroup provides per-action peak-RSS accounting via cgroup v2's
// memory.peak. On platforms without cgroup v2 (or without the delegation
// needed to create subgroups), NewSession returns an error and callers
// should fall back to rusage-based accounting.
//
// The common shape is: one Session per build, one Step per action. Each
// Step exposes a cgroup directory FD suitable for
// syscall.SysProcAttr.CgroupFD, so the child is spawned directly into a
// fresh, empty cgroup via CLONE_INTO_CGROUP. After the child exits,
// Step.Peak reads memory.peak and Step.Close removes the cgroup.
package cgroup

import (
	"context"
	"errors"
)

// ErrUnavailable indicates cgroup accounting is not usable in this
// process (wrong platform, no cgroup v2, memory controller not
// delegated, no write access, etc.). Callers should fall back.
var ErrUnavailable = errors.New("cgroup accounting unavailable")

// Session is a per-build cgroup accounting session. Methods are
// nil-safe: calling them on a nil Session returns ErrUnavailable (or a
// no-op, for Close).
type Session struct {
	impl *sessionImpl
}

// NewSession creates a session for the current process. It creates a
// subtree cgroup under siso's own cgroup, moves siso into a leaf
// (to satisfy cgroup v2's no-internal-processes rule), and enables
// the memory controller in the subtree. Returns an error wrapping
// ErrUnavailable if any of that fails.
func NewSession(ctx context.Context) (*Session, error) {
	impl, err := newSessionImpl(ctx)
	if err != nil {
		return nil, err
	}
	return &Session{impl: impl}, nil
}

// NewStep creates a fresh accounting cgroup for one action.
func (s *Session) NewStep() (*Step, error) {
	if s == nil || s.impl == nil {
		return nil, ErrUnavailable
	}
	impl, err := s.impl.newStep()
	if err != nil {
		return nil, err
	}
	return &Step{impl: impl}, nil
}

// Close moves siso back out of the leaf cgroup and removes the session
// cgroup. Best-effort: orphaned descendants can keep the cgroup alive,
// in which case the rmdir fails and a dangling dir is left behind.
func (s *Session) Close() error {
	if s == nil || s.impl == nil {
		return nil
	}
	return s.impl.close()
}

// Step is a per-action cgroup.
type Step struct {
	impl *stepImpl
}

// FD returns a directory file descriptor for the step's cgroup,
// suitable for syscall.SysProcAttr.CgroupFD on Linux. Returns -1 on
// non-Linux or if the step is unusable.
func (s *Step) FD() int {
	if s == nil || s.impl == nil {
		return -1
	}
	return s.impl.fd()
}

// Peak returns the peak memory use of the step's cgroup in bytes,
// read from memory.peak. Must be called after the child has exited.
func (s *Step) Peak() (int64, error) {
	if s == nil || s.impl == nil {
		return 0, ErrUnavailable
	}
	return s.impl.peak()
}

// Close closes the cgroup FD and removes the step's cgroup directory.
func (s *Step) Close() error {
	if s == nil || s.impl == nil {
		return nil
	}
	return s.impl.close()
}
