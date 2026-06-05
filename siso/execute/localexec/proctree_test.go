// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/execute"
)

// The scripts below record the action's own pid to "pgid" and every spawned
// descendant's pid to "pids/<pid>" (one file per process, so concurrent
// writers can't interleave), all relative to the action's workspace. With
// Setpgid the action's pid doubles as its process group id.
const (
	// scriptTree spawns a backgrounded child and an orphaned grandchild (its
	// intermediate parent sh exits immediately, reparenting it to init without
	// changing its process group), then replaces itself with a long sleep.
	scriptTree = `echo $$ > pgid
sh -c 'echo $$ > pids/$$; exec sleep 300' &
sh -c 'sh -c "echo \$\$ > pids/\$\$; exec sleep 300" &' &
exec sleep 300`

	// scriptLeak backgrounds a child that inherits the action's stdout pipe
	// and outlives it, then exits successfully right away.
	scriptLeak = `echo $$ > pgid
sh -c 'echo $$ > pids/$$; exec sleep 300' &
exit 0`

	// scriptFast finishes almost immediately and spawns nothing.
	scriptFast = `echo $$ > pgid`
)

// newTreeAction returns an execute.Cmd running script in a fresh workspace
// prepared with an empty pids/ directory.
func newTreeAction(t *testing.T, script string) (*execute.Cmd, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "pids"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &execute.Cmd{
		Args:          []string{"sh", "-c", script},
		Env:           os.Environ(),
		WorkspaceRoot: dir,
	}, dir
}

// processGone reports whether pid is gone. A zombie counts as gone: it is
// dead (it can't touch outputs anymore) but stays in the process table until
// init/launchd reaps it, which is outside localexec's control — its parent
// died with it. Pid reuse within a test's seconds-long window would make a
// dead pid look alive, but Linux allocates pids sequentially from a 4M space
// (macOS ~100k), so a wrap during the test is not realistic.
func processGone(pid int) bool {
	if syscall.Kill(pid, 0) == syscall.ESRCH {
		return true
	}
	out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return true // ps failed: the pid vanished between the two checks
	}
	return strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

// readPidFile returns the pid recorded in path, or 0 if it isn't there yet.
func readPidFile(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	p, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || p <= 0 {
		return 0
	}
	return p
}

// readPidDir returns the pids recorded in dir, skipping incomplete files.
func readPidDir(dir string) []int {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var pids []int
	for _, e := range ents {
		if p := readPidFile(filepath.Join(dir, e.Name())); p > 0 {
			pids = append(pids, p)
		}
	}
	return pids
}

// waitForTree polls until the action in dir has recorded its own pid and n
// descendant pids, so a test can act once the whole tree is provably running.
// Returns 0, nil on timeout. Must not t.Fatal: it runs in stress goroutines.
func waitForTree(dir string, n int) (pid int, pids []int) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pid = readPidFile(filepath.Join(dir, "pgid"))
		pids = readPidDir(filepath.Join(dir, "pids"))
		if pid > 0 && len(pids) >= n {
			return pid, pids
		}
		time.Sleep(5 * time.Millisecond)
	}
	return 0, nil
}

// killTree SIGKILLs any recorded process that is still alive, so a failing
// run doesn't litter the machine with 300s sleeps.
func killTree(pid int, pids []int) {
	for _, p := range append([]int{pid}, pids...) {
		if p > 0 && !processGone(p) {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
	}
}

// TestActionKillsOrphanedGrandchild verifies that cancelling an action kills
// every process it spawned — including a backgrounded child and an orphaned
// grandchild whose parent already exited — not just the direct child, and
// that the run only returns once they are all gone.
func TestActionKillsOrphanedGrandchild(t *testing.T) {
	cmd, dir := newTreeAction(t, scriptTree)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := runViaHelper(ctx, cmd)
		done <- err
	}()

	pid, pids := waitForTree(dir, 2)
	if pid == 0 {
		t.Fatal("action did not record its pid and 2 descendant pids in time")
	}
	t.Cleanup(func() { killTree(pid, pids) })
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Errorf("runViaHelper err = nil, want cancellation error")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("runViaHelper did not return after cancellation")
	}

	for _, p := range append([]int{pid}, pids...) {
		if !processGone(p) {
			t.Errorf("descendant pid %d of action pid %d still alive after cancel, want gone", p, pid)
		}
	}
}

// TestActionDoesNotHangOnLeakedStdout verifies that an action that exits
// successfully but leaks a background child holding its stdout pipe (a) does
// not hang the run, (b) is still reported as exit 0, and (c) has the leaked
// child killed before the run returns.
func TestActionDoesNotHangOnLeakedStdout(t *testing.T) {
	cmd, dir := newTreeAction(t, scriptLeak)

	type result struct {
		res *rpb.ActionResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := runViaHelper(t.Context(), cmd)
		done <- result{res: res, err: err}
	}()

	pid, pids := waitForTree(dir, 1)
	if pid == 0 {
		t.Fatal("action did not record its pid and a descendant pid in time")
	}
	t.Cleanup(func() { killTree(pid, pids) })

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("runViaHelper: %v", r.err)
		}
		if got, want := r.res.ExitCode, int32(0); got != want {
			t.Errorf("exit code = %d, want %d", got, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("runViaHelper hung on an exited action whose leaked child holds its stdout pipe")
	}

	for _, p := range pids {
		if !processGone(p) {
			t.Errorf("leaked child pid %d still alive after the action exited, want gone", p)
		}
	}
}

// TestProcessTreeStress runs many concurrent actions that fork descendants
// and cancels them at random points, verifying that no descendant survives a
// finished action, nothing hangs, and no unexpected error surfaces.
func TestProcessTreeStress(t *testing.T) {
	const n = 96
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			shape := i % 3
			var script string
			switch shape {
			case 0:
				script = scriptTree
			case 1:
				script = scriptLeak
			case 2:
				script = scriptFast
			}
			cmd, dir := newTreeAction(t, script)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			done := make(chan error, 1)
			go func() {
				_, err := runViaHelper(ctx, cmd)
				done <- err
			}()

			var pid int
			var pids []int
			switch shape {
			case 0:
				// Cancel mid-run, once the whole tree is provably running.
				pid, pids = waitForTree(dir, 2)
				if pid == 0 {
					t.Errorf("action %d (shape %d): tree did not come up in time", i, shape)
					return
				}
				time.Sleep(time.Duration(5+rand.IntN(295)) * time.Millisecond)
				cancel()
			case 1:
				// Never cancelled; the action exits 0 on its own.
				pid, pids = waitForTree(dir, 1)
				if pid == 0 {
					t.Errorf("action %d (shape %d): tree did not come up in time", i, shape)
					return
				}
			case 2:
				// Cancel racing with completion of a near-instant action.
				time.Sleep(time.Duration(rand.IntN(5)) * time.Millisecond)
				cancel()
			}
			t.Cleanup(func() { killTree(pid, pids) })

			var err error
			select {
			case err = <-done:
			case <-time.After(30 * time.Second):
				t.Errorf("action %d (shape %d): runViaHelper did not return", i, shape)
				return
			}
			switch shape {
			case 0:
				if err == nil {
					t.Errorf("action %d (shape %d): err = nil, want cancellation error", i, shape)
				}
			case 1:
				if err != nil {
					t.Errorf("action %d (shape %d): err = %v, want nil", i, shape, err)
				}
			case 2:
				// Cancellation raced with completion; either outcome is fine.
			}

			// Shape 2 may finish (or be cancelled) before recording its pid;
			// pick up whatever it managed to write.
			if pid == 0 {
				pid = readPidFile(filepath.Join(dir, "pgid"))
				if pid == 0 {
					return
				}
			}
			for _, p := range append([]int{pid}, pids...) {
				if !processGone(p) {
					t.Errorf("action %d (shape %d): pid %d (action pid %d) still alive after run returned, want gone", i, shape, p, pid)
				}
			}
		})
	}
	wg.Wait()
}
