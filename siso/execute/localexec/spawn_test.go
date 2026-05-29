// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.chromium.org/build/siso/execute"
)

func helperCmd(t *testing.T, args ...string) *execute.Cmd {
	t.Helper()
	return &execute.Cmd{
		Args:          args,
		Env:           os.Environ(),
		WorkspaceRoot: t.TempDir(),
	}
}

// TestRunViaHelperOutputAndExit checks that stdout/stderr come back inline in the
// result and the exit code is reported.
func TestRunViaHelperOutputAndExit(t *testing.T) {
	cmd := helperCmd(t, "sh", "-c", "echo out; echo err 1>&2; exit 3")
	res, err := runViaHelper(t.Context(), cmd)
	if err != nil {
		t.Fatalf("runViaHelper: err=%v", err)
	}
	if res.ExitCode != 3 {
		t.Errorf("exit code = %d, want 3", res.ExitCode)
	}
	if got := strings.TrimSpace(string(res.StdoutRaw)); got != "out" {
		t.Errorf("stdout = %q, want %q", got, "out")
	}
	if got := strings.TrimSpace(string(res.StderrRaw)); got != "err" {
		t.Errorf("stderr = %q, want %q", got, "err")
	}
}

// TestRunViaHelperLargeOutput sends output larger than protodelim's default
// 4 MiB message cap (which we disable with MaxSize: -1) but under maxOutputBytes,
// so it must round-trip verbatim through the delimited wire without truncation.
func TestRunViaHelperLargeOutput(t *testing.T) {
	const n = 8 << 20 // 8 MiB: above the 4 MiB default cap, below the 16 MiB output cap.
	cmd := helperCmd(t, "sh", "-c", fmt.Sprintf("head -c %d /dev/zero | tr '\\0' a", n))
	res, err := runViaHelper(t.Context(), cmd)
	if err != nil {
		t.Fatalf("runViaHelper: %v", err)
	}
	if got, want := len(res.StdoutRaw), n; got != want {
		t.Fatalf("stdout len = %d, want %d", got, want)
	}
	if got := bytes.Count(res.StdoutRaw, []byte{'a'}); got != n {
		t.Errorf("stdout has %d 'a' bytes, want %d (corrupted round-trip)", got, n)
	}
}

// TestRunViaHelperConcurrent runs many actions at once over the one multiplexed
// connection and checks each gets its own result and output (no crossed wires).
func TestRunViaHelperConcurrent(t *testing.T) {
	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	outs := make([]string, n)
	for i := range n {
		wg.Go(func() {
			marker := fmt.Sprintf("marker-%d", i)
			cmd := helperCmd(t, "sh", "-c", "echo "+marker)
			res, err := runViaHelper(t.Context(), cmd)
			if err != nil {
				errs[i] = err
				return
			}
			outs[i] = strings.TrimSpace(string(res.StdoutRaw))
		})
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Errorf("action %d: %v", i, errs[i])
			continue
		}
		if want := fmt.Sprintf("marker-%d", i); outs[i] != want {
			t.Errorf("action %d: stdout = %q, want %q", i, outs[i], want)
		}
	}
}

// TestRunViaHelperCancel checks that cancelling the context promptly terminates
// the helper's child instead of waiting for it to finish on its own.
func TestRunViaHelperCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	cmd := helperCmd(t, "sleep", "60")
	start := time.Now()
	_, err := runViaHelper(ctx, cmd)
	elapsed := time.Since(start)
	if err == nil {
		t.Errorf("err = nil, want a cancellation error")
	}
	if elapsed > 10*time.Second {
		t.Errorf("cancellation took %v, want it to be prompt", elapsed)
	}
}

// TestHelperExitsOnConnClose verifies the parent-death contract: when siso's end
// of the control socket closes, the helper observes EOF and exits.
func TestHelperExitsOnConnClose(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Launch(exe)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := c.conn.close(); err != nil {
		t.Fatalf("close conn: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = c.cmd.Wait()
		close(exited)
	}()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		_ = c.cmd.Process.Kill()
		t.Fatal("helper did not exit after the control connection closed")
	}
}

// TestRunViaHelperEnv checks that cmd.Env reaches the child through the helper.
func TestRunViaHelperEnv(t *testing.T) {
	cmd := &execute.Cmd{
		Args:          []string{"sh", "-c", `printf %s "$SPAWN_TEST_VAR"`},
		Env:           append(os.Environ(), "SPAWN_TEST_VAR=hello"),
		WorkspaceRoot: t.TempDir(),
	}
	res, err := runViaHelper(t.Context(), cmd)
	if err != nil {
		t.Fatalf("runViaHelper: %v", err)
	}
	if got, want := string(res.StdoutRaw), "hello"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

// TestWrappedActionViaHelper exercises the nsjail/strace executor pattern (copy
// the Cmd, wrap Args, delegate to Run) through the helper; `env` is the wrapper.
func TestWrappedActionViaHelper(t *testing.T) {
	inner := []string{"sh", "-c", "echo real-out; echo real-err 1>&2; exit 7"}
	cmd := &execute.Cmd{
		Args:          inner,
		Env:           os.Environ(),
		WorkspaceRoot: t.TempDir(),
	}
	cmd.StdoutWriter()
	cmd.StderrWriter()
	wrapped := &execute.Cmd{}
	*wrapped = *cmd
	wrapped.Args = append([]string{"env"}, inner...)

	err := LocalExec{}.Run(t.Context(), wrapped)
	wrappedRes, _ := wrapped.ActionResult()
	cmd.SetActionResult(wrappedRes, false)

	ee, ok := errors.AsType[execute.ExitError](err)
	if !ok {
		t.Fatalf("Run err = %v, want execute.ExitError", err)
	}
	if ee.ExitCode != 7 {
		t.Errorf("exit = %d, want 7", ee.ExitCode)
	}
	res, _ := cmd.ActionResult()
	if got, want := strings.TrimSpace(string(res.StdoutRaw)), "real-out"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got, want := strings.TrimSpace(string(res.StderrRaw)), "real-err"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

// TestHelperDeathUnblocksRun verifies that if the helper dies mid-action,
// runViaHelper still returns: the closed control socket fails the pending
// Run via readLoop, rather than hanging.
func TestHelperDeathUnblocksRun(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := Launch(exe)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	orig := spawnHelper
	spawnHelper = func() (*Client, error) { return client, nil }
	t.Cleanup(func() { spawnHelper = orig })

	// ctx stays live while we wait below; the unblock under test must come from
	// the helper dying, not from ctx cancellation (which only happens at cleanup).
	ctx := t.Context()
	tmp := t.TempDir()
	done := make(chan error, 1)
	go func() {
		cmd := &execute.Cmd{
			Args:          []string{"sleep", "30"},
			Env:           os.Environ(),
			WorkspaceRoot: tmp,
		}
		_, err := runViaHelper(ctx, cmd)
		done <- err
	}()

	// Let the action start its child, then kill the helper (not the child).
	time.Sleep(300 * time.Millisecond)
	if err := client.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}

	select {
	case err := <-done:
		if err == nil {
			t.Errorf("runViaHelper returned nil, want an error after helper death")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("runViaHelper hung after helper death")
	}
}

// TestHelperDrainsOnConnClose verifies that if the control socket closes mid-action
// (siso gone), the helper cancels and reaps the child before exiting.
func TestHelperDrainsOnConnClose(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := Launch(exe)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	orig := spawnHelper
	spawnHelper = func() (*Client, error) { return client, nil }
	t.Cleanup(func() { spawnHelper = orig })

	tmp := t.TempDir()
	pidfile := filepath.Join(tmp, "pid")
	ctx := t.Context()
	go func() {
		cmd := &execute.Cmd{
			// Record the pid, then become a long sleep (same process, via exec)
			// so cancelling the action signals exactly this pid.
			Args:          []string{"sh", "-c", "echo $$ > " + pidfile + "; exec sleep 30"},
			Env:           os.Environ(),
			WorkspaceRoot: tmp,
		}
		_, _ = runViaHelper(ctx, cmd)
	}()

	// Wait for the child to record its pid.
	var pid int
	for range 500 {
		if b, err := os.ReadFile(pidfile); err == nil {
			if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && p > 0 {
				pid = p
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("child did not record its pid")
	}

	// Simulate siso death: close the control socket. The helper must drain
	// (cancel + kill + reap the child) before exiting.
	if err := client.conn.close(); err != nil {
		t.Fatalf("close conn: %v", err)
	}
	exited := make(chan struct{})
	go func() { _ = client.cmd.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(15 * time.Second):
		_ = client.cmd.Process.Kill()
		t.Fatal("helper did not exit after the control connection closed")
	}

	// The child must have been killed during the drain, not orphaned.
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		// It may still be in the middle of being reaped; give it a brief grace.
		time.Sleep(500 * time.Millisecond)
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("child pid %d still alive after helper exit (kill(0)=%v), want ESRCH (orphaned)", pid, err)
		}
	}
}

// TestLaunchSetsOwnProcessGroup verifies Launch puts the helper in its own process
// group, so a terminal Ctrl-C or group SIGTERM to siso doesn't reach it directly.
func TestLaunchSetsOwnProcessGroup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Launch(exe)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	t.Cleanup(func() {
		_ = c.conn.close()
		_ = c.cmd.Process.Kill()
		_ = c.cmd.Wait()
	})

	pid := c.cmd.Process.Pid
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatalf("Getpgid(%d): %v", pid, err)
	}
	if pgid != pid {
		t.Errorf("helper pgid = %d, want it to lead its own group (== pid %d)", pgid, pid)
	}
	if self, err := syscall.Getpgid(0); err == nil && pgid == self {
		t.Errorf("helper pgid = %d shares the test process group %d; want its own", pgid, self)
	}
}

// TestRunViaHelperNonUTF8 proves non-UTF-8 argv and env round-trip through the
// helper verbatim (protobuf bytes preserve what JSON would coerce to U+FFFD).
func TestRunViaHelperNonUTF8(t *testing.T) {
	rawArg := []byte{0xff, 0xfe, 0x61} // invalid UTF-8 lead bytes + 'a'
	rawEnv := []byte{0xfd, 0xfc, 0x62} // different invalid bytes + 'b'
	cmd := &execute.Cmd{
		// $1 is the raw arg (printed to stdout); $SPAWN_RAW is the raw env value
		// (printed to stderr). printf %s emits the bytes with no trailing newline.
		Args:          []string{"sh", "-c", `printf %s "$1"; printf %s "$SPAWN_RAW" 1>&2`, "sh", string(rawArg)},
		Env:           append(os.Environ(), "SPAWN_RAW="+string(rawEnv)),
		WorkspaceRoot: t.TempDir(),
	}
	res, err := runViaHelper(t.Context(), cmd)
	if err != nil {
		t.Fatalf("runViaHelper: %v", err)
	}
	if got := res.StdoutRaw; !bytes.Equal(got, rawArg) {
		t.Errorf("stdout (arg round-trip) = % x, want % x", got, rawArg)
	}
	if got := res.StderrRaw; !bytes.Equal(got, rawEnv) {
		t.Errorf("stderr (env round-trip) = % x, want % x", got, rawEnv)
	}
}

// TestCapOutput checks the helper's output truncation: output within the cap is
// returned unchanged; oversize output keeps a head and tail around a marker, with
// the middle dropped. (Truncation runs in the helper process, so this exercises
// the pure function directly rather than over the wire.)
func TestCapOutput(t *testing.T) {
	orig := maxOutputBytes
	maxOutputBytes = 1024
	t.Cleanup(func() { maxOutputBytes = orig })

	// At the cap: returned unchanged.
	small := bytes.Repeat([]byte("x"), maxOutputBytes)
	if got := capOutput(small); !bytes.Equal(got, small) {
		t.Errorf("capOutput(small): len = %d, want %d (unchanged)", len(got), len(small))
	}

	// Over the cap: head + marker + tail, with the distinct middle dropped.
	head := bytes.Repeat([]byte("H"), 600)
	mid := bytes.Repeat([]byte("M"), 4000)
	tail := bytes.Repeat([]byte("T"), 600)
	big := bytes.Join([][]byte{head, mid, tail}, nil)
	got := capOutput(big)

	half := maxOutputBytes / 2
	marker := fmt.Sprintf("\n\n...[%d bytes truncated by spawn helper]...\n\n", len(big)-2*half)
	if !bytes.Contains(got, []byte(marker)) {
		t.Errorf("capOutput(big): missing marker %q\ngot %q", marker, got)
	}
	if !bytes.HasPrefix(got, big[:half]) {
		t.Errorf("capOutput(big): head not preserved")
	}
	if !bytes.HasSuffix(got, big[len(big)-half:]) {
		t.Errorf("capOutput(big): tail not preserved")
	}
	if want := 2*half + len(marker); len(got) != want {
		t.Errorf("capOutput(big): len = %d, want %d", len(got), want)
	}
}
