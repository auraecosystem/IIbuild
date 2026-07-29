// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"go.chromium.org/build/sitc/internal/fusemount"
	"go.chromium.org/build/sitc/vfs"
)

type lifecycleOps struct {
	mountInfo       func(string) (string, string, bool, error)
	unmount         func(string) error
	forceUnmount    func(string) error
	stopDaemonGroup func(int, uint64, string) error
	readFile        func(string) ([]byte, error)
	removeAll       func(string) error
}

func defaultLifecycleOps() lifecycleOps {
	return lifecycleOps{
		mountInfo: mountInfo,
		unmount: func(path string) error {
			return exec.Command("fusermount3", "-u", path).Run()
		},
		forceUnmount: func(path string) error {
			fusemount.ForceUnmount(path)
			return nil
		},
		stopDaemonGroup: stopDaemonGroup,
		readFile:        os.ReadFile,
		removeAll:       os.RemoveAll,
	}
}

func validateOwnerRecord(rec *ownerRecord, lexicalDest, canonicalDest string) error {
	if rec.Version != ownerRecordVersion {
		return fmt.Errorf("owner file version %d, want %d", rec.Version, ownerRecordVersion)
	}
	if rec.LexicalDest == "" {
		return errors.New("owner file has an empty lexical destination")
	}
	if lexicalDest != "" && rec.LexicalDest != lexicalDest {
		return fmt.Errorf("owner lexical destination %q does not match requested %q", rec.LexicalDest, lexicalDest)
	}
	if !filepath.IsAbs(rec.CanonicalDest) || filepath.Clean(rec.CanonicalDest) != rec.CanonicalDest {
		return fmt.Errorf("owner canonical destination %q is not a clean absolute path", rec.CanonicalDest)
	}
	if canonicalDest != "" && rec.CanonicalDest != canonicalDest {
		return fmt.Errorf("owner canonical destination %q does not match requested %q", rec.CanonicalDest, canonicalDest)
	}
	const prefix = "sitc-vfs-"
	if len(rec.Tag) != len(prefix)+32 || rec.Tag[:min(len(rec.Tag), len(prefix))] != prefix {
		return fmt.Errorf("owner mount tag %q has an invalid format", rec.Tag)
	}
	suffix := rec.Tag[len(prefix):]
	if decoded, err := hex.DecodeString(suffix); err != nil || len(decoded) != 16 || hex.EncodeToString(decoded) != suffix {
		return fmt.Errorf("owner mount tag %q has an invalid format", rec.Tag)
	}
	emptyIdentity := rec.PID == 0 && rec.StartTime == 0 && rec.BootID == ""
	fullIdentity := rec.PID > 0 && rec.StartTime > 0 && rec.BootID != ""
	if !emptyIdentity && !fullIdentity {
		return fmt.Errorf("owner daemon identity is partial (pid=%d start=%d boot=%q)", rec.PID, rec.StartTime, rec.BootID)
	}
	return nil
}

func inspectOwnedMount(rec *ownerRecord, ops lifecycleOps) (bool, error) {
	fstype, source, mounted, err := ops.mountInfo(rec.CanonicalDest)
	if err != nil {
		return false, fmt.Errorf("read mount table: %w", err)
	}
	if mounted && !ownerMountAccepted(fstype, source, rec.Tag) {
		return false, fmt.Errorf("%s has mount type %q and source %q, want type %q and source %q", rec.CanonicalDest, fstype, source, "fuse.sitc-vfs", rec.Tag)
	}
	return mounted, nil
}

func unmountOwned(rec *ownerRecord, ops lifecycleOps) error {
	if err := ops.unmount(rec.CanonicalDest); err != nil {
		if forceErr := ops.forceUnmount(rec.CanonicalDest); forceErr != nil {
			return errors.Join(err, forceErr)
		}
	}
	return nil
}

// quiesceWorkspace stops all activity that can mount rec.CanonicalDest. It
// accepts only the exact recorded mount and proves the path is unmounted.
func quiesceWorkspace(rec *ownerRecord, ops lifecycleOps) error {
	mounted, err := inspectOwnedMount(rec, ops)
	if err != nil {
		return err
	}
	if mounted {
		if err := unmountOwned(rec, ops); err != nil {
			return fmt.Errorf("unmount %s: %w", rec.CanonicalDest, err)
		}
	}
	if err := ops.stopDaemonGroup(rec.PID, rec.StartTime, rec.BootID); err != nil {
		return fmt.Errorf("stop daemon group: %w", err)
	}
	// A daemon that was already inside mount(2) can land after the first
	// check. Inspect and unmount once more after the whole group is gone.
	mounted, err = inspectOwnedMount(rec, ops)
	if err != nil {
		return err
	}
	if mounted {
		if err := unmountOwned(rec, ops); err != nil {
			return fmt.Errorf("unmount late mount at %s: %w", rec.CanonicalDest, err)
		}
	}
	if mounted, err := inspectOwnedMount(rec, ops); err != nil {
		return err
	} else if mounted {
		return fmt.Errorf("%s remains mounted after daemon shutdown", rec.CanonicalDest)
	}
	return nil
}

func cleanupFailedClone(wsLogDir string, rec *ownerRecord, fresh bool, ops lifecycleOps) error {
	if err := quiesceWorkspace(rec, ops); err != nil {
		return err
	}
	if fresh {
		if err := ops.removeAll(wsLogDir); err != nil {
			return fmt.Errorf("remove fresh workspace metadata: %w", err)
		}
	}
	return nil
}

func waitForReadiness(dest, tag string, exited <-chan error, timeout, poll time.Duration, ops lifecycleOps) (string, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	type readResult struct {
		data []byte
		err  error
	}
	readResults := make(chan readResult, 1)
	pending := false
	checkMount := func() error {
		fstype, source, mounted, err := ops.mountInfo(dest)
		if err != nil {
			return fmt.Errorf("read mount table: %w", err)
		}
		if !mounted {
			return nil
		}
		if !ownerMountAccepted(fstype, source, tag) {
			return fmt.Errorf("unexpected mount at %s: type %q source %q", dest, fstype, source)
		}
		if !pending {
			pending = true
			go func() {
				data, err := ops.readFile(filepath.Join(dest, vfs.EndpointFileName))
				readResults <- readResult{data: data, err: err}
			}()
		}
		return nil
	}
	if err := checkMount(); err != nil {
		return "", err
	}
	for {
		select {
		case result := <-readResults:
			pending = false
			if result.err == nil && len(result.data) > 0 {
				return string(result.data), nil
			}
		case err := <-exited:
			return "", fmt.Errorf("daemon exited during startup: %v", err)
		case <-timer.C:
			return "", errors.New("timeout waiting for exact tagged mount and endpoint")
		case <-ticker.C:
			if err := checkMount(); err != nil {
				return "", err
			}
		}
	}
}

func publishDaemonIdentityAndRelease(wsLogDir string, rec *ownerRecord, pid int, gate *os.File) error {
	defer gate.Close()
	start, err := processStartTime(pid)
	if err != nil {
		return fmt.Errorf("read daemon start time: %w", err)
	}
	bootID := currentBootID()
	if bootID == "" {
		return errors.New("read current boot ID")
	}
	rec.PID = pid
	rec.StartTime = start
	rec.BootID = bootID
	if err := writeOwnerRecord(wsLogDir, rec); err != nil {
		return fmt.Errorf("write complete owner record: %w", err)
	}
	if n, err := gate.Write([]byte{1}); err != nil {
		return fmt.Errorf("release startup gate: %w", err)
	} else if n != 1 {
		return fmt.Errorf("release startup gate: wrote %d bytes, want 1", n)
	}
	return nil
}

func processGroupGone(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := unix.Kill(-pid, 0)
	return errors.Is(err, syscall.ESRCH)
}

func daemonGroupLive(rec *ownerRecord) (bool, error) {
	if rec.PID == 0 && rec.StartTime == 0 && rec.BootID == "" {
		return false, nil
	}
	if rec.BootID != currentBootID() {
		if processGroupGone(rec.PID) {
			return false, nil
		}
		return false, fmt.Errorf("recorded daemon is from boot %q but process group %d exists", rec.BootID, rec.PID)
	}
	pidfd, err := unix.PidfdOpen(rec.PID, 0)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) && processGroupGone(rec.PID) {
			return false, nil
		}
		return false, fmt.Errorf("pidfd_open(%d): %w", rec.PID, err)
	}
	defer unix.Close(pidfd)
	start, err := processStartTime(rec.PID)
	if err != nil || start != rec.StartTime {
		if processGroupGone(rec.PID) {
			return false, nil
		}
		return false, fmt.Errorf("PID %d does not match recorded start time and its process group exists", rec.PID)
	}
	pgid, err := unix.Getpgid(rec.PID)
	if err != nil {
		return false, fmt.Errorf("getpgid(%d): %w", rec.PID, err)
	}
	if pgid != rec.PID {
		return false, fmt.Errorf("daemon PID %d has process group %d", rec.PID, pgid)
	}
	return true, nil
}

// stopDaemonGroup verifies the recorded leader and kills its whole process
// group. It waits for both the leader pidfd and all group members to vanish.
func stopDaemonGroup(pid int, wantStart uint64, wantBootID string) error {
	if pid == 0 && wantStart == 0 && wantBootID == "" {
		return nil
	}
	if pid <= 0 || wantStart == 0 || wantBootID == "" {
		return errors.New("partial daemon identity")
	}
	if wantBootID != currentBootID() {
		if processGroupGone(pid) {
			return nil
		}
		return fmt.Errorf("daemon boot ID %q does not match current boot", wantBootID)
	}
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) && processGroupGone(pid) {
			return nil
		}
		return fmt.Errorf("pidfd_open(%d): %w", pid, err)
	}
	defer unix.Close(pidfd)
	start, err := processStartTime(pid)
	if err != nil || start != wantStart {
		if processGroupGone(pid) {
			return nil
		}
		return fmt.Errorf("PID %d does not match recorded start time", pid)
	}
	pgid, err := unix.Getpgid(pid)
	if err != nil {
		return fmt.Errorf("getpgid(%d): %w", pid, err)
	}
	if pgid != pid {
		return fmt.Errorf("daemon PID %d has process group %d", pid, pgid)
	}
	if err := unix.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill process group %d: %w", pid, err)
	}
	pollfd := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	n, err := unix.Poll(pollfd, 5000)
	if err != nil {
		return fmt.Errorf("wait for daemon PID %d: %w", pid, err)
	}
	if n == 0 {
		return fmt.Errorf("timeout waiting for daemon PID %d", pid)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !processGroupGone(pid) {
		if time.Now().After(deadline) {
			return fmt.Errorf("timeout waiting for process group %d", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}
