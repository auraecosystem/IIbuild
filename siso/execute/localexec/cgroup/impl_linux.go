// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build linux

package cgroup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	log "github.com/golang/glog"
	"golang.org/x/sys/unix"
)

const cgroupFSRoot = "/sys/fs/cgroup"

type sessionImpl struct {
	// subtree is the per-build cgroup (siso.<pid>). Step cgroups are
	// created as subdirectories of this path.
	subtree string
	// nextStep produces unique step IDs for cgroup names.
	nextStep atomic.Uint64
}

type stepImpl struct {
	dir   string
	dirFD int
}

func newSessionImpl(_ context.Context) (*sessionImpl, error) {
	selfRel, err := readSelfCgroup()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	self := filepath.Join(cgroupFSRoot, selfRel)

	// Find the lowest ancestor that already delegates the memory
	// controller to its children, and host our session cgroup there.
	// We deliberately avoid modifying subtree_control on any existing
	// cgroup: siso's own scope is typically shared with other user
	// processes (shell, editor, etc.) and enabling +memory there
	// would violate the no-internal-processes rule.
	parent, err := findMemoryDelegatingParent(self)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}

	// Clean up session cgroups left behind by previous siso invocations
	// that died without running their Close path (SIGKILL, os.Exit,
	// crash, etc.).
	cleanStaleSessions(parent)

	subtree := filepath.Join(parent, fmt.Sprintf("siso.%d", os.Getpid()))
	if err := os.Mkdir(subtree, 0o755); err != nil {
		return nil, fmt.Errorf("%w: mkdir %s: %v", ErrUnavailable, subtree, err)
	}
	// Enable memory in the session subtree so step cgroups can account.
	// subtree currently has no processes, so the no-internal-processes
	// rule does not apply.
	if err := os.WriteFile(filepath.Join(subtree, "cgroup.subtree_control"), []byte("+memory"), 0); err != nil {
		os.Remove(subtree)
		return nil, fmt.Errorf("%w: enable memory in %s: %v", ErrUnavailable, subtree, err)
	}
	return &sessionImpl{subtree: subtree}, nil
}

func (s *sessionImpl) newStep() (*stepImpl, error) {
	n := s.nextStep.Add(1)
	dir := filepath.Join(s.subtree, fmt.Sprintf("step-%d", n))
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, fmt.Errorf("cgroup mkdir %s: %w", dir, err)
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		os.Remove(dir)
		return nil, fmt.Errorf("cgroup open %s: %w", dir, err)
	}
	return &stepImpl{dir: dir, dirFD: fd}, nil
}

func (s *sessionImpl) close() error {
	// Best-effort: rmdir will fail if any descendants remain (e.g. a
	// step cgroup whose Close() was skipped). Leave dangling dirs for
	// the session cleanup to handle.
	if err := os.Remove(s.subtree); err != nil {
		log.Warningf("cgroup session close: %v", err)
	}
	return nil
}

func (s *stepImpl) fd() int {
	return s.dirFD
}

func (s *stepImpl) peak() (int64, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, "memory.peak"))
	if err != nil {
		return 0, fmt.Errorf("read memory.peak: %w", err)
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse memory.peak: %w", err)
	}
	return v, nil
}

func (s *stepImpl) close() error {
	if s.dirFD >= 0 {
		if err := syscall.Close(s.dirFD); err != nil {
			log.Warningf("close cgroup fd: %v", err)
		}
		s.dirFD = -1
	}
	if err := os.Remove(s.dir); err != nil {
		return fmt.Errorf("rmdir %s: %w", s.dir, err)
	}
	return nil
}

// readSelfCgroup parses /proc/self/cgroup and returns the cgroup v2
// path (the portion after "0::"). Returns an error if the process is
// in hybrid/v1 mode or the file is malformed.
func readSelfCgroup() (string, error) {
	f, err := os.Open("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			return rest, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("no cgroup v2 entry in /proc/self/cgroup")
}

// findMemoryDelegatingParent walks up from self to the root of the
// cgroup hierarchy, returning the lowest ancestor whose
// cgroup.subtree_control contains "memory". Such an ancestor has
// delegated memory accounting to its direct children, so a new
// sub-cgroup created under it can account memory without any further
// subtree_control changes.
func findMemoryDelegatingParent(self string) (string, error) {
	for dir := filepath.Dir(self); strings.HasPrefix(dir, cgroupFSRoot); dir = filepath.Dir(dir) {
		ok, err := hasMemoryInSubtreeControl(dir)
		if err != nil {
			return "", err
		}
		if ok {
			return dir, nil
		}
		if dir == cgroupFSRoot {
			break
		}
	}
	return "", errors.New("no ancestor cgroup delegates the memory controller")
}

func hasMemoryInSubtreeControl(dir string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "cgroup.subtree_control"))
	if err != nil {
		return false, err
	}
	for c := range strings.FieldsSeq(string(data)) {
		if c == "memory" {
			return true, nil
		}
	}
	return false, nil
}

// cleanStaleSessions scans parent for siso.<pid> directories and
// removes any whose PID is no longer running. Live sessions are left
// alone. Best-effort: failures are logged and skipped.
func cleanStaleSessions(parent string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pidStr, ok := strings.CutPrefix(e.Name(), "siso.")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidStr)
		if err != nil {
			continue
		}
		if pidAlive(pid) {
			continue
		}
		dir := filepath.Join(parent, e.Name())
		if err := removeCgroupTree(dir); err != nil {
			log.Warningf("clean stale cgroup %s: %v", dir, err)
		}
	}
}

// pidAlive reports whether /proc/<pid> exists, i.e. whether some
// process currently has that PID. It does not verify the process is
// actually siso — a collision with a reused PID would cause us to
// skip cleanup until that process also exits.
func pidAlive(pid int) bool {
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

// removeCgroupTree rmdirs dir and all of its descendant cgroups
// bottom-up. Returns an error if any rmdir fails (typically EBUSY,
// meaning the cgroup still has running processes — an orphaned build
// child reparented to init, for example).
func removeCgroupTree(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if err := removeCgroupTree(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}
