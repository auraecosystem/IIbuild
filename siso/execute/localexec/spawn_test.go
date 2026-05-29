// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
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

// TestRunViaHelperOutputAndExit checks that stdout/stderr stream back through
// the SCM_RIGHTS pipes and the exit code is reported.
func TestRunViaHelperOutputAndExit(t *testing.T) {
	cmd := helperCmd(t, "sh", "-c", "echo out; echo err 1>&2; exit 3")
	res, err := runLocalViaHelper(t.Context(), cmd)
	if err != nil {
		t.Fatalf("runLocalViaHelper: err=%v", err)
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

// TestRunViaHelperConcurrent runs many actions at once over the single
// multiplexed connection and checks each gets its own result and output, i.e.
// the id mux and the per-action pipes never cross wires.
func TestRunViaHelperConcurrent(t *testing.T) {
	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	outs := make([]string, n)
	for i := range n {
		wg.Go(func() {
			marker := fmt.Sprintf("marker-%d", i)
			cmd := helperCmd(t, "sh", "-c", "echo "+marker)
			res, err := runLocalViaHelper(t.Context(), cmd)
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
	_, err := runLocalViaHelper(ctx, cmd)
	elapsed := time.Since(start)
	if err == nil {
		t.Errorf("err = nil, want a cancellation error")
	}
	if elapsed > 10*time.Second {
		t.Errorf("cancellation took %v, want it to be prompt", elapsed)
	}
}

// TestHelperExitsOnConnClose verifies the parent-death contract: when siso's end
// of the control socket closes, the helper observes EOF and exits. This is the
// only shutdown mechanism (no death pipe), and it relies on the socketpair fds
// being close-on-exec so the helper does not inherit a copy of our end.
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
