// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package fusemount recovers wedged FUSE mounts left behind by a crashed
// or hung daemon. A bare fusermount3 -u fails on a busy stale mount and
// leaves clients blocked in D state forever; writing to the fusectl abort
// file first tears the connection down so the lazy unmount can finish.
package fusemount

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.chromium.org/build/sitc/internal/logf"
)

// probeTimeout is how long a stat on the mountpoint may block before the
// mount counts as wedged. A healthy daemon answers in microseconds.
const probeTimeout = 2 * time.Second

// RecoverStale force-unmounts the FUSE mount at mountpoint if it is dead:
// its daemon is gone (stat fails with ENOTCONN) or hung (stat blocks). A
// healthy foreign mount is left alone. Returns whether it recovered one.
func RecoverStale(mountpoint string) bool {
	minor, ok := connMinor(mountpoint)
	if !ok {
		return false
	}
	if alive(mountpoint) {
		logf.Warnf("FUSE: mountpoint %s already has a live FUSE mount; not recovering it", mountpoint)
		return false
	}
	logf.Infof("FUSE: Recovering stale FUSE mount at %s (connection %d)", mountpoint, minor)
	ForceUnmount(mountpoint)
	return true
}

// ForceUnmount aborts the kernel FUSE connection for the mount at
// mountpoint, so any client wedged in it errors out, then lazy-unmounts.
func ForceUnmount(mountpoint string) {
	abortConnection(mountpoint)
	_ = exec.Command("fusermount3", "-uz", mountpoint).Run()
	_ = exec.Command("fusermount", "-uz", mountpoint).Run()
}

// alive reports whether the FUSE mount at mountpoint answers a stat within
// probeTimeout. The stat runs in its own goroutine: on a wedged mount it
// can block indefinitely, and the goroutine is deliberately leaked then.
func alive(mountpoint string) bool {
	done := make(chan error, 1)
	go func() {
		var st syscall.Stat_t
		done <- syscall.Stat(mountpoint, &st)
	}()
	select {
	case err := <-done:
		return err == nil
	case <-time.After(probeTimeout):
		return false
	}
}

// abortConnection writes to the fusectl abort file for the FUSE mount at
// mountpoint. No-op with a warning if the mount cannot be identified.
func abortConnection(mountpoint string) {
	minor, ok := connMinor(mountpoint)
	if !ok {
		return
	}
	abortPath := fmt.Sprintf("/sys/fs/fuse/connections/%d/abort", minor)
	if err := os.WriteFile(abortPath, []byte("1"), 0o200); err != nil {
		logf.Warnf("FUSE: Failed to abort FUSE connection %d: %v", minor, err)
		return
	}
	logf.Infof("FUSE: Aborted FUSE connection %d for %s", minor, mountpoint)
}

// connMinor returns the device minor of the FUSE mount at mountpoint,
// which is also the connection's directory name under
// /sys/fs/fuse/connections. ok is false if mountpoint is not a FUSE mount.
func connMinor(mountpoint string) (minor int, ok bool) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return 0, false
	}
	return connMinorFromMountinfo(data, mountpoint)
}

// connMinorFromMountinfo is connMinor over already-read mountinfo content.
func connMinorFromMountinfo(data []byte, mountpoint string) (minor int, ok bool) {
	// mountinfo line: <id> <pid> <maj:min> <root> <mountpoint> <opts>... - <fstype> <source> <superopts>
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || unescapeMountinfo(fields[4]) != mountpoint {
			continue
		}
		sep := -1
		for i := 5; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+1 >= len(fields) {
			continue
		}
		fstype := fields[sep+1]
		if fstype != "fuse" && !strings.HasPrefix(fstype, "fuse.") {
			continue
		}
		majMin := strings.SplitN(fields[2], ":", 2)
		if len(majMin) != 2 {
			continue
		}
		m, err := strconv.Atoi(majMin[1])
		if err != nil {
			continue
		}
		return m, true
	}
	return 0, false
}

// unescapeMountinfo decodes the octal escapes the kernel uses for special
// characters in mountinfo paths (space, tab, newline, backslash).
func unescapeMountinfo(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
