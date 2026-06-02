// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/reapitest"
)

func runRacingNinjaTest(t *testing.T, dir string, refake *reapitest.Fake, customizeOpt func(*build.Options)) (build.Stats, error) {
	t.Helper()
	ctx := t.Context()
	var ds build.DataSource
	defer func() {
		err := ds.Close(ctx)
		if err != nil {
			t.Error(err)
		}
	}()
	ds.Client = reapitest.New(ctx, t, refake)
	ds.Cache = ds.Client.CacheStore()

	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile:  ".siso_fs_state",
		DataSource: ds,
	})
	defer cleanup()
	opt.REAPIClient = ds.Client
	if customizeOpt != nil {
		customizeOpt(&opt)
	}
	return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
}

func waitForFile(ctx context.Context, t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, timeout)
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

// We use localSema=1 and a slow dummy local step to block the main step's local racer.
// Case 1.1: Remote wins, local blocked before start.
func TestBuild_Racing_RemoteWins_LocalBeforeStart(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
                "pure": True,
            },
            {
                "name": "simple/local",
                "action": "local",
                "pure": False,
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
pool sync_pool
  depth = 1

rule local
  command = python3 -c "import os, sys, time, pathlib; pathlib.Path('racing_1_1_dummy1_running').touch(); any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_1_1_allow_dummy1')); pathlib.Path(sys.argv[1]).touch()" ${out}

rule dummy2_rule
  command = python3 -c "import os, sys, time, pathlib; any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_1_1_dummy1_running')); pathlib.Path(sys.argv[1]).touch()" ${out}
  pool = sync_pool

rule racing
  command = python3 -c "import sys, pathlib; pathlib.Path('racing_1_1_local_running').touch(); pathlib.Path(sys.argv[1]).touch()" ${out}

build racing_1_1_dummy1: local
build racing_1_1_dummy2: dummy2_rule
build racing_1_1_out: racing racing_1_1_dummy2

build all: phony racing_1_1_dummy1 racing_1_1_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_1_1_in"), "input")

	remoteDone := make(chan struct{})
	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			close(remoteDone)
			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "racing_1_1_out",
						Digest: digest.Empty.Proto(),
					},
				},
			}, nil
		},
	}

	// We run the build in a goroutine because it will block on dummy1.
	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, func(opt *build.Options) {
			opt.Limits.Local = 1 // Limit local to 1 to force blocking.
		})
		ch <- err
	}()

	// Wait for dummy1 to start and occupy localSema.
	waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_1_1_dummy1_running"), 5*time.Second)

	// Wait for remote to finish.
	select {
	case <-remoteDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for remoteDone")
	}

	// Now remote has won and cancelled local (which was blocked).
	// Allow dummy1 to finish so the build can complete.
	writeFile(t, filepath.Join(dir, "out/siso/racing_1_1_allow_dummy1"), "")

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that 'out' was built remotely and local racer didn't run.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_1_1_local_running")); err == nil {
		t.Errorf("local racer ran for 'out', but it should have been cancelled before starting")
	}

	if got, want := stats.Remote, 1; got != want {
		t.Errorf("stats.Remote = %d, want %d (out should be remote)", got, want)
	}
	if got, want := stats.Local, 2; got != want {
		t.Errorf("stats.Local = %d, want %d (dummy1 and dummy2 should be local)", got, want)
	}
}

// Case 1.2: Remote wins, local running (changed output).
func TestBuild_Racing_RemoteWins_LocalRunning(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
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

	// out is the racing step.
	// It touches 'out', then writes 'local_running' to signal it started.
	// Then it blocks on 'allow_local'.
	writeFile(t, filepath.Join(dir, "out/siso/build.ninja"), `
rule racing
  command = python3 -c "import os, sys, time, pathlib; pathlib.Path(sys.argv[1]).touch(); pathlib.Path('racing_1_2_local_running').touch(); any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_1_2_allow_local')); pathlib.Path('racing_1_2_local_done').touch()" ${out}

build racing_1_2_out: racing racing_1_2_in

build all: phony racing_1_2_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_1_2_in"), "input")

	// We will upload "remote content" to CAS.
	remoteContent := []byte("remote content")

	remoteDone := make(chan struct{})
	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Wait for local to start and modify output.
			waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_1_2_local_running"), 5*time.Second)

			// Upload remote content to CAS.
			d, err := fakere.CAS.Put(remoteContent)
			if err != nil {
				return nil, err
			}

			close(remoteDone)

			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "racing_1_2_out",
						Digest: d.ToProto(),
					},
				},
			}, nil
		},
	}

	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, nil)
		ch <- err
	}()

	// Wait for remote to finish.
	select {
	case <-remoteDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for remoteDone")
	}

	// Now remote has won and cancelled local (which was blocked on allow_local).
	// Siso will kill the local process. We do not write allow_local.

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that 'out' has remote content (meaning siso discarded local output
	// and downloaded remote output).
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/racing_1_2_out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(buf), string(remoteContent); got != want {
		t.Errorf("out content = %q, want %q (remote content)", got, want)
	}

	// We should not see local_done (local was cancelled before completion).
	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_1_2_local_done")); err == nil {
		t.Errorf("local racer ran to completion, but it should have been cancelled")
	}

	if got, want := stats.Remote, 1; got != want {
		t.Errorf("stats.Remote = %d, want %d (out should be remote)", got, want)
	}
}

// Case 1.3: Remote wins, local completed.
func TestBuild_Racing_RemoteWins_LocalCompleted(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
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

	// out is the racing step.
	// It touches 'out', writes 'local_running' to signal it started.
	// Then it waits for 'remote_done' to exist, meaning remote finished.
	// Then it touches 'local_done' and exits.
	writeFile(t, filepath.Join(dir, "out/siso/build.ninja"), `
rule racing
  command = python3 -c "import os, sys, pathlib, signal; signal.signal(signal.SIGINT, lambda s, f: (pathlib.Path('racing_1_3_local_done').touch(), sys.exit(1))); pathlib.Path(sys.argv[1]).touch(); pathlib.Path('racing_1_3_local_running').touch(); any(True for _ in range(10000000) if os.path.exists('racing_1_3_remote_done')); pathlib.Path('racing_1_3_local_done').touch()" ${out}

build racing_1_3_out: racing racing_1_3_in

build all: phony racing_1_3_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_1_3_in"), "input")

	remoteContent := []byte("remote content")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Wait for local to start.
			waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_1_3_local_running"), 5*time.Second)

			d, err := fakere.CAS.Put(remoteContent)
			if err != nil {
				return nil, err
			}

			// Write remote_done. Local will see this and finish.
			err = os.WriteFile(filepath.Join(dir, "out/siso/racing_1_3_remote_done"), nil, 0644)
			if err != nil {
				t.Error(err)
			}
			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "racing_1_3_out",
						Digest: d.ToProto(),
					},
				},
			}, nil
		},
	}

	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, nil)
		ch <- err
	}()

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that 'out' has remote content (remote won).
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/racing_1_3_out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(buf), string(remoteContent); got != want {
		t.Errorf("out content = %q, want %q (remote content)", got, want)
	}

	// We should see local_done because local ran to completion.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_1_3_local_done")); err != nil {
		t.Errorf("local racer did not run to completion, but it should have: %v", err)
	}

	if got, want := stats.Remote, 1; got != want {
		t.Errorf("stats.Remote = %d, want %d (out should be remote)", got, want)
	}
}

// Case 2.1: Remote fails (fallback), local blocked before start.
func TestBuild_Racing_RemoteFallback_LocalBeforeStart(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
                "pure": True,
            },
            {
                "name": "simple/local",
                "action": "local",
                "pure": False,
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
pool sync_pool
  depth = 1

rule local
  command = python3 -c "import os, sys, time, pathlib; pathlib.Path('racing_2_1_dummy1_running').touch(); any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_2_1_allow_dummy1')); pathlib.Path(sys.argv[1]).touch()" ${out}

rule dummy2_rule
  command = python3 -c "import os, sys, time, pathlib; any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_2_1_dummy1_running')); pathlib.Path(sys.argv[1]).touch()" ${out}
  pool = sync_pool

rule racing
  command = python3 -c "import sys, pathlib; pathlib.Path('racing_2_1_local_running').touch(); pathlib.Path(sys.argv[1]).write_text('local content')" ${out}

build racing_2_1_dummy1: local
build racing_2_1_dummy2: dummy2_rule
build racing_2_1_out: racing racing_2_1_dummy2

build all: phony racing_2_1_dummy1 racing_2_1_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_2_1_in"), "input")

	remoteDone := make(chan struct{})
	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			close(remoteDone)
			// Return fallback eligible error.
			return nil, status.Error(codes.OutOfRange, "remote execution out of range")
		},
	}

	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, func(opt *build.Options) {
			opt.Limits.Local = 1 // Limit local to 1 to force blocking.
		})
		ch <- err
	}()

	// Wait for dummy1 to start and occupy localSema.
	waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_2_1_dummy1_running"), 5*time.Second)

	// Wait for remote to fail.
	select {
	case <-remoteDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for remoteDone")
	}

	// Remote failed, fallback triggered. Siso waits for local to finish.
	// Allow dummy1 to finish so local racer can start.
	writeFile(t, filepath.Join(dir, "out/siso/racing_2_1_allow_dummy1"), "")

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that local racer ran.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_2_1_local_running")); err != nil {
		t.Errorf("local racer did not run, but it should have (remote failed and triggered fallback): %v", err)
	}

	// Verify output has local content.
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/racing_2_1_out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(buf), "local content"; got != want {
		t.Errorf("out content = %q, want %q (local content)", got, want)
	}

	if got, want := stats.Local, 3; got != want { // dummy1, dummy2, out (fallback)
		t.Errorf("stats.Local = %d, want %d (all local)", got, want)
	}
	if got, want := stats.LocalFallback, 1; got != want {
		t.Errorf("stats.LocalFallback = %d, want %d", got, want)
	}
}

// Case 2.2: Remote fails (fallback), local running.
func TestBuild_Racing_RemoteFallback_LocalRunning(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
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

	// out is the racing step.
	writeFile(t, filepath.Join(dir, "out/siso/build.ninja"), `
rule racing
  command = python3 -c "import os, sys, time, pathlib; pathlib.Path('racing_2_2_local_running').touch(); any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_2_2_allow_local')); pathlib.Path(sys.argv[1]).write_text('local content'); pathlib.Path('racing_2_2_local_done').touch()" ${out}

build racing_2_2_out: racing racing_2_2_in

build all: phony racing_2_2_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_2_2_in"), "input")

	remoteDone := make(chan struct{})
	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Wait for local to start.
			waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_2_2_local_running"), 5*time.Second)

			close(remoteDone)
			// Return fallback eligible error.
			return nil, status.Error(codes.OutOfRange, "remote execution out of range")
		},
	}

	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, nil)
		ch <- err
	}()

	// Wait for remote to fail.
	select {
	case <-remoteDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for remoteDone")
	}

	// Allow local to finish.
	writeFile(t, filepath.Join(dir, "out/siso/racing_2_2_allow_local"), "")

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that local racer ran to completion.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_2_2_local_done")); err != nil {
		t.Errorf("local racer did not run to completion, but it should have: %v", err)
	}

	// Verify output has local content.
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/racing_2_2_out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(buf), "local content"; got != want {
		t.Errorf("out content = %q, want %q (local content)", got, want)
	}

	if got, want := stats.Local, 1; got != want {
		t.Errorf("stats.Local = %d, want %d (out should be local)", got, want)
	}
	if got, want := stats.LocalFallback, 1; got != want {
		t.Errorf("stats.LocalFallback = %d, want %d", got, want)
	}
}

// Case 2.3: Remote fails (fallback), local completed.
func TestBuild_Racing_RemoteFallback_LocalCompleted(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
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

	// out is the racing step.
	writeFile(t, filepath.Join(dir, "out/siso/build.ninja"), `
rule racing
  command = python3 -c "import os, sys, pathlib; pathlib.Path('racing_2_3_local_running').touch(); any(True for _ in range(10000000) if os.path.exists('racing_2_3_remote_done')); pathlib.Path(sys.argv[1]).write_text('local content'); pathlib.Path('racing_2_3_local_done').touch()" ${out}

build racing_2_3_out: racing racing_2_3_in

build all: phony racing_2_3_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_2_3_in"), "input")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Wait for local to start.
			waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_2_3_local_running"), 5*time.Second)

			// Write remote_done. Local will see this and finish.
			err := os.WriteFile(filepath.Join(dir, "out/siso/racing_2_3_remote_done"), nil, 0644)
			if err != nil {
				t.Error(err)
			}
			// Return fallback eligible error.
			return nil, status.Error(codes.OutOfRange, "remote execution out of range")
		},
	}

	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, nil)
		ch <- err
	}()

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that local racer ran to completion.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_2_3_local_done")); err != nil {
		t.Errorf("local racer did not run to completion, but it should have: %v", err)
	}

	// Verify output has local content.
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/racing_2_3_out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(buf), "local content"; got != want {
		t.Errorf("out content = %q, want %q (local content)", got, want)
	}

	if got, want := stats.Local, 1; got != want {
		t.Errorf("stats.Local = %d, want %d (out should be local)", got, want)
	}
	if got, want := stats.LocalFallback, 1; got != want {
		t.Errorf("stats.LocalFallback = %d, want %d", got, want)
	}
}

// Case 3.1: Local wins, remote blocked before start.
func TestBuild_Racing_LocalWins_RemoteBeforeStart(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
                "pure": True,
            },
            {
                "name": "simple/dummy1",
                "action": "dummy1",
                "platform": {
                    "container-image": "dummy",
                },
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
rule dummy1
  command = python3 -c "import os, sys, time, pathlib; pathlib.Path('racing_3_1_dummy1_local_running').touch(); any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_3_1_allow_dummy1_local')); pathlib.Path(sys.argv[1]).touch()" ${out}

rule dummy2_rule
  command = python3 -c "import os, sys, time, pathlib; any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_3_1_dummy1_local_running')); pathlib.Path(sys.argv[1]).touch()" ${out}

rule racing
  command = python3 -c "import sys, pathlib; pathlib.Path('racing_3_1_local_running').touch(); pathlib.Path(sys.argv[1]).write_text('local content')" ${out}

build racing_3_1_dummy1: dummy1 racing_3_1_in
build racing_3_1_dummy2: dummy2_rule
build racing_3_1_out: racing racing_3_1_dummy2

build all: phony racing_3_1_dummy1 racing_3_1_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_3_1_in"), "input")

	dummy1Running := make(chan struct{})
	allowDummy1 := make(chan struct{})
	remoteRunning := make(chan struct{})

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			cmdMsg := &rpb.Command{}
			err := fakere.FetchProto(t.Context(), action.CommandDigest, cmdMsg)
			if err != nil {
				t.Error(err)
				return nil, err
			}
			isDummy1 := false
			for _, arg := range cmdMsg.Arguments {
				if strings.Contains(arg, "racing_3_1_dummy1") {
					isDummy1 = true
					break
				}
			}

			if isDummy1 {
				close(dummy1Running)
				select {
				case <-allowDummy1:
				case <-t.Context().Done():
					return nil, t.Context().Err()
				}
				return &rpb.ActionResult{
					ExitCode: 0,
					OutputFiles: []*rpb.OutputFile{
						{
							Path:   "racing_3_1_dummy1",
							Digest: digest.Empty.Proto(),
						},
					},
				}, nil
			}

			close(remoteRunning)
			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "racing_3_1_out",
						Digest: digest.Empty.Proto(),
					},
				},
			}, nil
		},
	}

	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, func(opt *build.Options) {
			opt.Limits.Remote = 1 // Limit remote to 1 to force blocking.
			opt.Limits.Local = 2  // Allow 2 local jobs (one for dummy1, one for out).
			opt.Verbose = true
		})
		ch <- err
	}()

	// Wait for dummy1 to start both remote and local racers.
	select {
	case <-dummy1Running:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for dummy1Running")
	}
	waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_3_1_dummy1_local_running"), 5*time.Second)

	// Wait for out's local racer to start and finish.
	waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_3_1_local_running"), 5*time.Second)
	waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_3_1_out"), 5*time.Second)

	// Now out has finished (local won). We can release dummy1's remote racer.
	// We do not release dummy1's local racer, Siso should cancel/kill it.
	close(allowDummy1)

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_3_1_local_running")); err != nil {
		t.Errorf("local racer did not run: %v", err)
	}
	select {
	case <-remoteRunning:
		t.Errorf("remote racer ran for 'out', but it should have been blocked and cancelled")
	default:
	}

	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/racing_3_1_out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(buf), "local content"; got != want {
		t.Errorf("out content = %q, want %q (local content)", got, want)
	}

	if got, want := stats.RacingLocal, 1; got != want {
		t.Errorf("stats.RacingLocal = %d, want %d", got, want)
	}
}

// Case 3.2: Local wins, remote running.
func TestBuild_Racing_LocalWins_RemoteRunning(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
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
rule racing
  command = python3 -c "import os, sys, time, pathlib; any(time.sleep(0.01) for _ in range(10000) if not os.path.exists('racing_3_2_remote_running')); pathlib.Path('racing_3_2_local_running').touch(); pathlib.Path(sys.argv[1]).write_text('local content'); pathlib.Path('racing_3_2_local_done').touch()" ${out}

build racing_3_2_out: racing racing_3_2_in

build all: phony racing_3_2_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_3_2_in"), "input")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			err := os.WriteFile(filepath.Join(dir, "out/siso/racing_3_2_remote_running"), nil, 0644)
			if err != nil {
				t.Error(err)
			}

			ctx := t.Context()
			for {
				if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_3_2_local_done")); err == nil {
					time.Sleep(50 * time.Millisecond)
					_ = os.WriteFile(filepath.Join(dir, "out/siso/racing_3_2_remote_done"), nil, 0644)
					return nil, status.Error(codes.Canceled, "canceled")
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				default:
					time.Sleep(5 * time.Millisecond)
				}
			}
		},
	}

	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, nil)
		ch <- err
	}()

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_3_2_local_done")); err != nil {
		t.Errorf("local racer did not run to completion: %v", err)
	}

	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/racing_3_2_out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(buf), "local content"; got != want {
		t.Errorf("out content = %q, want %q (local content)", got, want)
	}

	if got, want := stats.RacingLocal, 1; got != want {
		t.Errorf("stats.RacingLocal = %d, want %d", got, want)
	}
}

// Case 3.3: Local wins, remote completed.
func TestBuild_Racing_LocalWins_RemoteCompleted(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	build.SetExperimentForTest("racing")
	defer build.SetExperimentForTest("")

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

	writeFile(t, filepath.Join(dir, "build/config/siso/main.star"), `
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "rules": [
            {
                "name": "simple/racing",
                "action": "racing",
                "platform": {
                    "container-image": "dummy",
                },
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
rule racing
  command = python3 -c "import sys, pathlib; pathlib.Path('racing_3_3_local_running').touch(); pathlib.Path(sys.argv[1]).write_text('local content'); pathlib.Path('racing_3_3_local_done').touch()" ${out}

build racing_3_3_out: racing racing_3_3_in

build all: phony racing_3_3_out
`)

	writeFile(t, filepath.Join(dir, "out/siso/racing_3_3_in"), "input")

	remoteDone := make(chan struct{})
	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_3_3_local_running"), 5*time.Second)
			waitForFile(t.Context(), t, filepath.Join(dir, "out/siso/racing_3_3_local_done"), 5*time.Second)
			close(remoteDone)

			// Add a small sleep to ensure the local process exit is fully processed
			// by Siso's process tracking before the remote execution returns.
			time.Sleep(50 * time.Millisecond)

			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "racing_3_3_out",
						Digest: digest.Empty.Proto(),
					},
				},
			}, nil
		},
	}

	ch := make(chan error, 1)
	var stats build.Stats
	go func() {
		var err error
		stats, err = runRacingNinjaTest(t, dir, fakere, nil)
		ch <- err
	}()

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "out/siso/racing_3_3_local_done")); err != nil {
		t.Errorf("local racer did not run to completion: %v", err)
	}
	select {
	case <-remoteDone:
	default:
		t.Errorf("remote racer did not run to completion")
	}

	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/racing_3_3_out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(buf), "local content"; got != want {
		t.Errorf("out content = %q, want %q (local content)", got, want)
	}

	if got, want := stats.RacingLocal, 1; got != want {
		t.Errorf("stats.RacingLocal = %d, want %d", got, want)
	}
}
