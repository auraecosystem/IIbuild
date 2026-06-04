// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
)

const testTimeout = 20 * time.Second

func waitForFile(t *testing.T, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timeout waiting for file %s: %v", path, ctx.Err())
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
}

// Test schedule for abs path correctly. b/354792946
func TestBuild_Local_AbsPath(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	topdir := tempDir(t)

	dir := filepath.Join(topdir, "src")
	err := os.MkdirAll(dir, 0755)
	if err != nil {
		t.Fatal(err)
	}
	buildercacheDir := filepath.Join(topdir, "buildercache")
	buildercacheDir, err = filepath.Abs(buildercacheDir)
	if err != nil {
		t.Fatal(err)
	}
	err = os.MkdirAll(buildercacheDir, 0755)
	if err != nil {
		t.Fatal(err)
	}
	buildercacheDir = filepath.ToSlash(buildercacheDir)

	runNinjaTest := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile: ".siso_fs_state",
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	writeFile := func(t *testing.T, fname, content string) {
		t.Helper()
		err := os.MkdirAll(filepath.Dir(fname), 0755)
		if err != nil {
			t.Fatal(err)
		}
		err = os.WriteFile(fname, []byte(content), 0644)
		if err != nil {
			t.Fatal(err)
		}
	}

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def __stamp(ctx, cmd):
    ctx.actions.write(cmd.outputs[0])
    ctx.actions.exit(exit_status = 0)

__handlers = {
    "stamp": __stamp,
}

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/stamp",
                "action": "stamp",
                "handler": "stamp",
                "replace": True,
            },
        ],
    }
    return module(
        "config",
        step_config = json.encode(step_config),
        filegroups = {},
        handlers = __handlers,
    )
`)
	writeFile(t, filepath.Join(dir, "out/siso/build.ninja"), fmt.Sprintf(`
rule stamp
  command = touch ${out}

build gen/foo.inputdeps.stamp: stamp %s/foo.in

build all: phony gen/foo.inputdeps.stamp

build build.ninja: phony
`,
		// need to escape ":" (eps. on windows)
		strings.ReplaceAll(buildercacheDir, ":", "$:")))

	writeFile(t, filepath.Join(buildercacheDir, "foo.in"), "foo input")

	stats, err := runNinjaTest(t)
	if err != nil {
		t.Errorf("ninja %v; want nil err", err)
	}
	if stats.NoExec != 1 || stats.Done != stats.Total {
		t.Errorf("noexec=%d done=%d total=%d; want noexec=1 done=total: %#v", stats.NoExec, stats.Done, stats.Total, stats)
	}
}

func TestBuild_Local_Inputs(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinjaTest := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile: ".siso_fs_state",
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}
	fname := filepath.ToSlash(filepath.Join(dir, "test/input2"))
	hashfs.SetNoLazyForTest(fname)
	defer hashfs.SetNoLazyForTest()

	setupFiles(t, dir, t.Name(), nil)
	t.Logf("-- first build")
	stats, err := runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Done != stats.Total || stats.Local != 2 || stats.Total != 3 {
		t.Errorf("done=%d total=%d local=%d; want done=total=3 local=2: %#v", stats.Done, stats.Total, stats.Local, stats)
	}

	t.Logf("-- check input file is recorded in missing_digests")
	st, err := hashfs.Load(ctx, hashfs.Option{StateFile: filepath.Join(dir, "out/siso/.siso_fs_state")})
	if err != nil {
		t.Fatalf("hashfs load err: %v", err)
	}
	if !slices.Equal(st.MissingDigests, []string{fname}) {
		t.Errorf("missing_digests=%q; want=%q", st.MissingDigests, []string{fname})
	}

	t.Logf("-- confirm no-op")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Done != stats.Total || stats.Local != 0 || stats.Skipped != 3 || stats.Total != 3 {
		t.Errorf("done=%d total=%d skipped=%d local=%d; want done=total=skipped=3 local=0: %#v", stats.Done, stats.Total, stats.Skipped, stats.Local, stats)
	}

	touchFile(t, dir, "test/input2")
	t.Logf("-- second build")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Done != stats.Total || stats.Local != 1 || stats.Skipped != 2 || stats.Total != 3 {
		t.Errorf("done=%d total=%d skipped=%d local=%d; want done=total=3 skipped=2 local=1: %#v", stats.Done, stats.Total, stats.Skipped, stats.Local, stats)
	}

}

func TestBuild_Local_Cancel_ProcessGroup(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	// This test is Unix specific for group killing verification.
	if runtime.GOOS == "windows" {
		t.Skip("Skip on Windows")
	}

	ctx := t.Context()
	dir := tempDir(t)

	writeFile := func(t *testing.T, fname, content string) {
		t.Helper()
		err := os.MkdirAll(filepath.Dir(fname), 0755)
		if err != nil {
			t.Fatal(err)
		}
		err = os.WriteFile(fname, []byte(content), 0644)
		if err != nil {
			t.Fatal(err)
		}
	}

	writeFile(t, filepath.Join(dir, "parent.py"), `
import subprocess
import sys
import time
import pathlib
import os

pgid = os.getpgid(0)
pathlib.Path("parent_pgid").write_text(str(pgid))
pathlib.Path("parent_actual_pid").write_text(str(os.getpid()))

child = subprocess.Popen([sys.executable, '-c', 'import time, os, pathlib; pathlib.Path("child_pgid").write_text(str(os.getpgid(0))); time.sleep(100)'])
pathlib.Path("child_pid").write_text(str(child.pid))
pathlib.Path("parent_running").touch()
try:
    time.sleep(100)
except BaseException as e:
    pathlib.Path("parent_interrupted").write_text(type(e).__name__)
    raise
`)

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/run",
                "action": "run",
                "pure": True,
            },
        ],
    }
    return module(
        "config",
        step_config = json.encode(step_config),
        filegroups = {},
        handlers = {},
    )
`)

	writeFile(t, filepath.Join(dir, "out/siso/build.ninja"), `
rule run
  command = python3 ../../parent.py

build out.txt: run
build all: phony out.txt
`)

	// Run build with a cancelable context.
	runCtx, cancel := context.WithCancel(ctx)
	// We must defer cancel() here, but we will call it manually too.
	defer cancel()

	opt, graph, cleanup := setupBuild(runCtx, t, dir, hashfs.Option{
		StateFile: ".siso_fs_state",
	})
	defer cleanup()

	runErr := make(chan error, 1)
	go func() {
		_, err := ninjabuild.Run(runCtx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
		runErr <- err
	}()

	// Wait for parent to start.
	parentRunningFile := filepath.Join(dir, "out/siso/parent_running")
	waitForFile(t, parentRunningFile)

	// Read child PID.
	childPidFile := filepath.Join(dir, "out/siso/child_pid")
	waitForFile(t, childPidFile)
	pidBytes, err := os.ReadFile(childPidFile)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	_, err = fmt.Sscanf(string(pidBytes), "%d", &pid)
	if err != nil {
		t.Fatal(err)
	}

	// Read PGIDs to verify they are in the same group.
	parentPgidFile := filepath.Join(dir, "out/siso/parent_pgid")
	waitForFile(t, parentPgidFile)
	parentPgidBytes, err := os.ReadFile(parentPgidFile)
	if err != nil {
		t.Fatal(err)
	}
	parentPidFile := filepath.Join(dir, "out/siso/parent_actual_pid")
	waitForFile(t, parentPidFile)
	parentPidBytes, err := os.ReadFile(parentPidFile)
	if err != nil {
		t.Fatal(err)
	}
	childPgidFile := filepath.Join(dir, "out/siso/child_pgid")
	waitForFile(t, childPgidFile)
	childPgidBytes, err := os.ReadFile(childPgidFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("parent PID: %s, parent PGID: %s, child PGID: %s", strings.TrimSpace(string(parentPidBytes)), strings.TrimSpace(string(parentPgidBytes)), strings.TrimSpace(string(childPgidBytes)))

	// Cancel the build.
	cancel()

	// Wait for build to finish (it should fail with cancel error).
	err = <-runErr
	if err == nil {
		t.Error("build succeeded, want cancel error")
	}

	// Verify parent was interrupted.
	parentInterruptedFile := filepath.Join(dir, "out/siso/parent_interrupted")
	waitForFile(t, parentInterruptedFile)
	if interruptReason, err := os.ReadFile(parentInterruptedFile); err != nil {
		t.Errorf("parent was not interrupted: %v", err)
	} else {
		t.Logf("parent interrupted with: %s", string(interruptReason))
	}

	// Verify child process is dead.
	process, err := os.FindProcess(pid)
	if err == nil {
		dead := false
		for range 50 {
			err = process.Signal(syscall.Signal(0))
			if err != nil {
				if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
					dead = true
					break
				}
				t.Logf("Signal(0) returned error: %v", err)
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !dead {
			t.Errorf("child process %d is still running after 5s; last error: %v", pid, err)
			process.Kill()
		}
	}
}
