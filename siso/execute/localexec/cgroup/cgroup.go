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
//
// Session and Step are declared separately per platform: the Linux
// build provides the real implementation; other builds provide trivial
// stubs whose methods return ErrUnavailable so callers compile
// unchanged.
package cgroup

import "errors"

// ErrUnavailable indicates cgroup accounting is not usable in this
// process (wrong platform, no cgroup v2, memory controller not
// delegated, no write access, etc.). Callers should fall back.
var ErrUnavailable = errors.New("cgroup accounting unavailable")
