// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestAcquireWorkspaceLockContention checks that a second acquisition of the
// same per-destination lock fails while the first is held, and succeeds again
// once it is released.
func TestAcquireWorkspaceLockContention(t *testing.T) {
	home := t.TempDir()
	dest := "/some/canonical/dest"

	first, err := acquireWorkspaceLock(home, dest)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if _, err := acquireWorkspaceLock(home, dest); err == nil {
		t.Errorf("second acquire succeeded while first held, want contention error")
	}
	flags, err := unix.FcntlInt(first.Fd(), unix.F_GETFD, 0)
	if err != nil {
		t.Fatalf("F_GETFD: %v", err)
	}
	if flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("workspace lock fd is inheritable")
	}
	// A different destination is independent.
	if other, err := acquireWorkspaceLock(home, "/other/dest"); err != nil {
		t.Errorf("acquire for a different dest failed: %v", err)
	} else {
		_ = other.Close()
	}
	// Releasing the first lets a retry succeed.
	if err := first.Close(); err != nil {
		t.Fatalf("close first: %v", err)
	}
	again, err := acquireWorkspaceLock(home, dest)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	_ = again.Close()
}

// TestCanonicalizeResolvesAlias checks that canonicalize resolves a symlinked
// parent to the real path while never following the final component.
func TestCanonicalizeResolvesAlias(t *testing.T) {
	root := t.TempDir()
	realParent := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(realParent, "ws"), 0755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(realParent, alias); err != nil {
		t.Fatal(err)
	}

	got, err := canonicalize(filepath.Join(alias, "ws"))
	if err != nil {
		t.Fatalf("canonicalize: %v", err)
	}
	want := filepath.Join(realParent, "ws")
	if got != want {
		t.Errorf("canonicalize(alias/ws) = %q, want %q", got, want)
	}
}

// TestOwnerRecordRoundTrip checks that a written owner record reads back
// unchanged and validates.
func TestOwnerRecordRoundTrip(t *testing.T) {
	wsLogDir := t.TempDir()
	rec := &ownerRecord{
		Version:       ownerRecordVersion,
		LexicalDest:   "/home/u/ws",
		CanonicalDest: "/home/u/real/ws",
		Tag:           "sitc-vfs-0123456789abcdef0123456789abcdef",
		PID:           4321,
		StartTime:     99887766,
		BootID:        "boot-1234",
	}
	if err := writeOwnerRecord(wsLogDir, rec); err != nil {
		t.Fatalf("writeOwnerRecord: %v", err)
	}
	got, err := readOwnerRecord(wsLogDir)
	if err != nil {
		t.Fatalf("readOwnerRecord: %v", err)
	}
	if *got != *rec {
		t.Errorf("round-trip = %+v, want %+v", *got, *rec)
	}
}

// TestReadOwnerRecordFailsClosed checks that malformed, old, or incomplete
// owner metadata is rejected.
func TestReadOwnerRecordFailsClosed(t *testing.T) {
	// Missing is distinguishable, but callers fail closed rather than use a
	// legacy pidfile.
	if _, err := readOwnerRecord(t.TempDir()); !os.IsNotExist(err) {
		t.Errorf("missing owner file err = %v, want ErrNotExist", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sitc-vfs.pid"), []byte("123 456 boot"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readOwnerRecord(dir); !os.IsNotExist(err) {
		t.Errorf("pidfile-only metadata err = %v, want ErrNotExist", err)
	}

	// Malformed JSON is a hard error.
	dir = t.TempDir()
	if err := os.WriteFile(ownerFilePath(dir), []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readOwnerRecord(dir); err == nil || os.IsNotExist(err) {
		t.Errorf("malformed owner file err = %v, want a hard error", err)
	}

	// Wrong version is a hard error.
	dir = t.TempDir()
	writeRaw(t, dir, &ownerRecord{Version: 1, LexicalDest: "/a", CanonicalDest: "/b", Tag: "sitc-vfs-0123456789abcdef0123456789abcdef"})
	if _, err := readOwnerRecord(dir); err == nil || os.IsNotExist(err) {
		t.Errorf("version-mismatch owner file err = %v, want a hard error", err)
	}

	// A record missing the canonical dest (a lexically-mismatched or
	// incomplete file) is a hard error.
	dir = t.TempDir()
	writeRaw(t, dir, &ownerRecord{Version: ownerRecordVersion, LexicalDest: "/a", Tag: "sitc-vfs-0123456789abcdef0123456789abcdef"})
	if _, err := readOwnerRecord(dir); err == nil || os.IsNotExist(err) {
		t.Errorf("incomplete owner file err = %v, want a hard error", err)
	}
}

// writeRaw writes an owner record as JSON without going through the validating
// writer, so tests can plant malformed records.
func writeRaw(t *testing.T, wsLogDir string, rec *ownerRecord) {
	t.Helper()
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownerFilePath(wsLogDir), data, 0644); err != nil {
		t.Fatal(err)
	}
}

// TestOwnerMountAccepted checks exact-tag matching: only a FUSE mount whose
// source equals the recorded tag is accepted.
func TestOwnerMountAccepted(t *testing.T) {
	tag := "sitc-vfs-0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		fstype, source string
		want           bool
	}{
		{"fuse.sitc-vfs", tag, true},
		{"fuse", tag, false},
		{"fuse.sitc-vfs", "sitc-vfs-deadbee0", false}, // different tag
		{"fuse.sitc-vfs", "sitc-vfs", false},          // legacy source, not our tag
		{"ext4", tag, false},                          // not a fuse mount
	} {
		if got := ownerMountAccepted(tc.fstype, tc.source, tag); got != tc.want {
			t.Errorf("ownerMountAccepted(%q, %q, %q) = %v, want %v", tc.fstype, tc.source, tag, got, tc.want)
		}
	}
}

// TestRandomMountTagUnique checks that tags are prefixed and distinct.
func TestRandomMountTagUnique(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		tag, err := randomMountTag()
		if err != nil {
			t.Fatalf("randomMountTag: %v", err)
		}
		if len(tag) <= len("sitc-vfs-") || tag[:len("sitc-vfs-")] != "sitc-vfs-" {
			t.Fatalf("tag %q missing sitc-vfs- prefix", tag)
		}
		if seen[tag] {
			t.Fatalf("duplicate tag %q", tag)
		}
		seen[tag] = true
	}
}

func TestValidateOwnerRecord(t *testing.T) {
	lexical := "/home/u/alias/ws"
	canonical := "/home/u/real/ws"
	valid := ownerRecord{
		Version:       ownerRecordVersion,
		LexicalDest:   lexical,
		CanonicalDest: canonical,
		Tag:           "sitc-vfs-0123456789abcdef0123456789abcdef",
	}
	if err := validateOwnerRecord(&valid, lexical, canonical); err != nil {
		t.Fatalf("valid gated owner: %v", err)
	}
	full := valid
	full.PID, full.StartTime, full.BootID = 123, 456, "boot"
	if err := validateOwnerRecord(&full, lexical, canonical); err != nil {
		t.Fatalf("valid full owner: %v", err)
	}
	for name, mutate := range map[string]func(*ownerRecord){
		"lexical mismatch":   func(r *ownerRecord) { r.LexicalDest += "-other" },
		"canonical relative": func(r *ownerRecord) { r.CanonicalDest = "relative" },
		"canonical unclean":  func(r *ownerRecord) { r.CanonicalDest += "/.." },
		"bad tag":            func(r *ownerRecord) { r.Tag = "sitc-vfs-short" },
		"partial identity":   func(r *ownerRecord) { r.PID = 123 },
		"negative PID": func(r *ownerRecord) {
			r.PID, r.StartTime, r.BootID = -123, 456, "boot"
		},
	} {
		t.Run(name, func(t *testing.T) {
			rec := valid
			mutate(&rec)
			if err := validateOwnerRecord(&rec, lexical, canonical); err == nil {
				t.Errorf("validateOwnerRecord(%+v) succeeded", rec)
			}
		})
	}
}

func TestWaitForReadinessIgnoresStaleEndpoint(t *testing.T) {
	tag := "sitc-vfs-0123456789abcdef0123456789abcdef"
	checks := 0
	reads := 0
	ops := lifecycleOps{
		mountInfo: func(string) (string, string, bool, error) {
			checks++
			if checks < 3 {
				return "", "", false, nil
			}
			return "fuse.sitc-vfs", tag, true, nil
		},
		readFile: func(string) ([]byte, error) {
			reads++
			return []byte("unix:///ready"), nil
		},
	}
	got, err := waitForReadiness("/ws", tag, make(chan error), time.Second, time.Millisecond, ops)
	if err != nil || got != "unix:///ready" {
		t.Fatalf("waitForReadiness = %q, %v", got, err)
	}
	if reads != 1 {
		t.Errorf("endpoint reads = %d, want 1 after exact mount", reads)
	}
}

func TestWaitForReadinessRetriesReadFailure(t *testing.T) {
	tag := "sitc-vfs-0123456789abcdef0123456789abcdef"
	reads := 0
	ops := lifecycleOps{
		mountInfo: func(string) (string, string, bool, error) {
			return "fuse.sitc-vfs", tag, true, nil
		},
		readFile: func(string) ([]byte, error) {
			reads++
			if reads == 1 {
				return nil, syscall.ENOENT
			}
			return []byte("unix:///ready"), nil
		},
	}
	got, err := waitForReadiness("/ws", tag, make(chan error), time.Second, time.Millisecond, ops)
	if err != nil || got != "unix:///ready" {
		t.Fatalf("waitForReadiness = %q, %v", got, err)
	}
	if reads != 2 {
		t.Errorf("endpoint reads = %d, want 2 after retrying ENOENT", reads)
	}
}

func TestWaitForReadinessBlockedReadTimesOut(t *testing.T) {
	tag := "sitc-vfs-0123456789abcdef0123456789abcdef"
	readCalls := make(chan struct{}, 100)
	unblock := make(chan struct{})
	defer close(unblock)
	ops := lifecycleOps{
		mountInfo: func(string) (string, string, bool, error) {
			return "fuse.sitc-vfs", tag, true, nil
		},
		readFile: func(string) ([]byte, error) {
			readCalls <- struct{}{}
			<-unblock
			return nil, errors.New("unmounted")
		},
	}
	type result struct {
		endpoint string
		err      error
	}
	resultCh := make(chan result, 1)
	go func() {
		endpoint, err := waitForReadiness("/ws", tag, make(chan error), 100*time.Millisecond, time.Millisecond, ops)
		resultCh <- result{endpoint: endpoint, err: err}
	}()

	select {
	case <-readCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("endpoint read did not start")
	}
	select {
	case result := <-resultCh:
		if result.endpoint != "" || result.err == nil || !strings.Contains(result.err.Error(), "timeout waiting") {
			t.Fatalf("waitForReadiness = %q, %v; want timeout", result.endpoint, result.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitForReadiness did not enforce its timeout while the endpoint read was blocked")
	}
	if got := len(readCalls); got != 0 {
		t.Errorf("additional endpoint reads = %d, want 0 while the first read was blocked", got)
	}
}

func TestWaitForReadinessBlockedReadReturnsOnDaemonExit(t *testing.T) {
	tag := "sitc-vfs-0123456789abcdef0123456789abcdef"
	readStarted := make(chan struct{}, 1)
	unblock := make(chan struct{})
	defer close(unblock)
	exited := make(chan error, 1)
	ops := lifecycleOps{
		mountInfo: func(string) (string, string, bool, error) {
			return "fuse.sitc-vfs", tag, true, nil
		},
		readFile: func(string) ([]byte, error) {
			readStarted <- struct{}{}
			<-unblock
			return nil, errors.New("unmounted")
		},
	}
	type result struct {
		endpoint string
		err      error
	}
	resultCh := make(chan result, 1)
	go func() {
		endpoint, err := waitForReadiness("/ws", tag, exited, 5*time.Second, time.Millisecond, ops)
		resultCh <- result{endpoint: endpoint, err: err}
	}()

	select {
	case <-readStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("endpoint read did not start")
	}
	exited <- errors.New("daemon failed")
	select {
	case result := <-resultCh:
		if result.endpoint != "" || result.err == nil || !strings.Contains(result.err.Error(), "daemon exited during startup: daemon failed") {
			t.Fatalf("waitForReadiness = %q, %v; want daemon-exit error", result.endpoint, result.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitForReadiness did not return after daemon exit while the endpoint read was blocked")
	}
}

func TestProcessGroupGoneRejectsNonpositivePID(t *testing.T) {
	// 1<<30 is outside Linux's PID range, so without the guard its negation
	// would be probed as a nonexistent positive process and reported gone.
	for _, pid := range []int{0, -1, -1 << 30} {
		if processGroupGone(pid) {
			t.Errorf("processGroupGone(%d) = true, want false", pid)
		}
	}
}

func TestQuiesceWorkspaceRejectsWrongMount(t *testing.T) {
	for _, tc := range []struct{ fstype, source string }{
		{"ext4", "disk"},
		{"fuse.sitc-vfs", "wrong-tag"},
		{"fuse", "sitc-vfs-0123456789abcdef0123456789abcdef"},
	} {
		unmounts := 0
		rec := &ownerRecord{CanonicalDest: "/ws", Tag: "sitc-vfs-0123456789abcdef0123456789abcdef"}
		ops := lifecycleOps{
			mountInfo:       func(string) (string, string, bool, error) { return tc.fstype, tc.source, true, nil },
			unmount:         func(string) error { unmounts++; return nil },
			forceUnmount:    func(string) error { unmounts++; return nil },
			stopDaemonGroup: func(int, uint64, string) error { return nil },
		}
		if err := quiesceWorkspace(rec, ops); err == nil {
			t.Errorf("quiesceWorkspace(%q, %q) succeeded", tc.fstype, tc.source)
		}
		if unmounts != 0 {
			t.Errorf("quiesceWorkspace(%q, %q) unmounted %d times", tc.fstype, tc.source, unmounts)
		}
	}
}

func TestQuiesceWorkspaceCatchesLateMount(t *testing.T) {
	tag := "sitc-vfs-0123456789abcdef0123456789abcdef"
	states := []bool{false, true, false}
	checks := 0
	unmounts := 0
	ops := lifecycleOps{
		mountInfo: func(string) (string, string, bool, error) {
			mounted := states[min(checks, len(states)-1)]
			checks++
			return "fuse.sitc-vfs", tag, mounted, nil
		},
		unmount:         func(string) error { unmounts++; return nil },
		forceUnmount:    func(string) error { return nil },
		stopDaemonGroup: func(int, uint64, string) error { return nil },
	}
	if err := quiesceWorkspace(&ownerRecord{CanonicalDest: "/ws", Tag: tag}, ops); err != nil {
		t.Fatalf("quiesceWorkspace: %v", err)
	}
	if unmounts != 1 {
		t.Errorf("unmounts = %d, want 1 for late mount", unmounts)
	}
}

func TestCleanupFailedClonePreservesRecoveryState(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		t.Run(fmt.Sprintf("fresh=%v", fresh), func(t *testing.T) {
			removed := 0
			ops := lifecycleOps{
				mountInfo: func(string) (string, string, bool, error) { return "", "", false, nil },
				unmount:   func(string) error { return nil }, forceUnmount: func(string) error { return nil },
				stopDaemonGroup: func(int, uint64, string) error { return nil },
				removeAll:       func(string) error { removed++; return nil },
			}
			if err := cleanupFailedClone("/metadata", &ownerRecord{CanonicalDest: "/ws"}, fresh, ops); err != nil {
				t.Fatalf("cleanupFailedClone: %v", err)
			}
			want := 0
			if fresh {
				want = 1
			}
			if removed != want {
				t.Errorf("removeAll calls = %d, want %d", removed, want)
			}
		})
	}
}

func TestCleanupFailureRetainsMetadata(t *testing.T) {
	removed := 0
	ops := lifecycleOps{
		mountInfo:       func(string) (string, string, bool, error) { return "", "", false, nil },
		stopDaemonGroup: func(int, uint64, string) error { return errors.New("timeout") },
		removeAll:       func(string) error { removed++; return nil },
	}
	if err := cleanupFailedClone("/metadata", &ownerRecord{CanonicalDest: "/ws"}, true, ops); err == nil {
		t.Fatalf("cleanupFailedClone succeeded, want error")
	}
	if removed != 0 {
		t.Errorf("metadata removed despite teardown error")
	}
}

func TestProcessGroupHelper(t *testing.T) {
	if os.Getenv("SITC_PROCESS_GROUP_HELPER") == "" {
		t.Skip("helper subprocess")
	}
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	fmt.Println(child.Process.Pid)
	select {}
}

func TestStopDaemonGroupKillsDescendants(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessGroupHelper$")
	cmd.Env = append(os.Environ(), "SITC_PROCESS_GROUP_HELPER=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read descendant PID: %v", err)
	}
	descendant, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("parse descendant PID %q: %v", line, err)
	}
	start, err := processStartTime(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("processStartTime: %v", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	if err := stopDaemonGroup(cmd.Process.Pid, start, currentBootID()); err != nil {
		t.Fatalf("stopDaemonGroup: %v", err)
	}
	<-waited
	for _, pid := range []int{cmd.Process.Pid, descendant} {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("PID %d still exists: %v", pid, err)
		}
	}
}

func TestOwnerPublicationPrecedesGateRelease(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	wsLogDir := t.TempDir()
	rec := &ownerRecord{
		Version:       ownerRecordVersion,
		LexicalDest:   "/lexical/ws",
		CanonicalDest: "/canonical/ws",
		Tag:           "sitc-vfs-0123456789abcdef0123456789abcdef",
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	observed := make(chan error, 1)
	go func() {
		data := make([]byte, 1)
		if _, err := r.Read(data); err != nil {
			observed <- err
			return
		}
		if data[0] != 1 {
			observed <- fmt.Errorf("gate byte = %d", data[0])
			return
		}
		got, err := readOwnerRecord(wsLogDir)
		if err == nil && (got.PID == 0 || got.StartTime == 0 || got.BootID == "") {
			err = fmt.Errorf("gate opened before complete owner publication: %+v", got)
		}
		observed <- err
	}()
	if err := publishDaemonIdentityAndRelease(wsLogDir, rec, cmd.Process.Pid, w); err != nil {
		t.Fatalf("publishDaemonIdentityAndRelease: %v", err)
	}
	if err := <-observed; err != nil {
		t.Fatal(err)
	}
}

func TestOwnerWriteFailureClosesGate(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	parent := t.TempDir()
	wsLogDir := filepath.Join(parent, "not-a-directory")
	if err := os.WriteFile(wsLogDir, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	rec := &ownerRecord{}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := publishDaemonIdentityAndRelease(wsLogDir, rec, cmd.Process.Pid, w); err == nil {
		t.Fatalf("publishDaemonIdentityAndRelease succeeded")
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/self/fd/%d", r.Fd()))
	if err != nil {
		t.Fatalf("read gate: %v", err)
	}
	if len(data) != 0 {
		t.Errorf("failed publication released gate data %v", data)
	}
}
