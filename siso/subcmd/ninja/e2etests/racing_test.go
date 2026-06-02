// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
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

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	start := time.Now()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Since(start) > timeout {
			t.Fatalf("timeout waiting for file %s", path)
		}
		time.Sleep(5 * time.Millisecond)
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
  command = touch dummy1_running && while [ ! -f allow_dummy1 ]; do sleep 0.01; done; touch ${out}

rule dummy2_rule
  command = while [ ! -f dummy1_running ]; do sleep 0.01; done; touch ${out}
  pool = sync_pool

rule racing
  command = touch local_running && touch ${out}

build dummy1: local
build dummy2: dummy2_rule
build out: racing dummy2

build all: phony dummy1 out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Write remote_done to signal we finished.
			err := os.WriteFile(filepath.Join(dir, "out/siso/remote_done"), nil, 0644)
			if err != nil {
				t.Error(err)
			}
			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "out",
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
	waitForFile(t, filepath.Join(dir, "out/siso/dummy1_running"), 5*time.Second)

	// Wait for remote to finish.
	waitForFile(t, filepath.Join(dir, "out/siso/remote_done"), 5*time.Second)

	// Now remote has won and cancelled local (which was blocked).
	// Allow dummy1 to finish so the build can complete.
	writeFile(t, filepath.Join(dir, "out/siso/allow_dummy1"), "")

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that 'out' was built remotely and local racer didn't run.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_running")); err == nil {
		t.Errorf("local racer ran for 'out', but it should have been cancelled before starting")
	}

	if stats.Remote != 1 {
		t.Errorf("stats.Remote = %d; want 1 (out should be remote)", stats.Remote)
	}
	if stats.Local != 2 {
		t.Errorf("stats.Local = %d; want 2 (dummy1 and dummy2 should be local)", stats.Local)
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
  command = touch ${out} && touch local_running && while [ ! -f allow_local ]; do sleep 0.01; done; touch local_done

build out: racing in

build all: phony out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

	// We will upload "remote content" to CAS.
	remoteContent := []byte("remote content")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Wait for local to start and modify output.
			waitForFile(t, filepath.Join(dir, "out/siso/local_running"), 5*time.Second)

			// Upload remote content to CAS.
			d, err := fakere.CAS.Put(remoteContent)
			if err != nil {
				return nil, err
			}

			// Write remote_done.
			err = os.WriteFile(filepath.Join(dir, "out/siso/remote_done"), nil, 0644)
			if err != nil {
				t.Error(err)
			}

			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "out",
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
	waitForFile(t, filepath.Join(dir, "out/siso/remote_done"), 5*time.Second)

	// Now remote has won and cancelled local (which was blocked on allow_local).
	// Siso will kill the local process. We do not write allow_local.

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that 'out' has remote content (meaning siso discarded local output
	// and downloaded remote output).
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != string(remoteContent) {
		t.Errorf("out content = %q; want %q (remote content)", string(buf), string(remoteContent))
	}

	// We should not see local_done (local was cancelled before completion).
	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_done")); err == nil {
		t.Errorf("local racer ran to completion, but it should have been cancelled")
	}

	if stats.Remote != 1 {
		t.Errorf("stats.Remote = %d; want 1 (out should be remote)", stats.Remote)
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
  command = touch ${out} && touch local_running && while [ ! -f remote_done ]; do sleep 0.01; done; touch local_done
 
build out: racing in
 
build all: phony out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

	remoteContent := []byte("remote content")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Wait for local to start.
			waitForFile(t, filepath.Join(dir, "out/siso/local_running"), 5*time.Second)

			d, err := fakere.CAS.Put(remoteContent)
			if err != nil {
				return nil, err
			}

			// Write remote_done. Local will see this and finish.
			err = os.WriteFile(filepath.Join(dir, "out/siso/remote_done"), nil, 0644)
			if err != nil {
				t.Error(err)
			}

			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "out",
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
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != string(remoteContent) {
		t.Errorf("out content = %q; want %q (remote content)", string(buf), string(remoteContent))
	}

	// We should see local_done because local ran to completion.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_done")); err != nil {
		t.Errorf("local racer did not run to completion, but it should have: %v", err)
	}

	if stats.Remote != 1 {
		t.Errorf("stats.Remote = %d; want 1 (out should be remote)", stats.Remote)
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
  command = touch dummy1_running && while [ ! -f allow_dummy1 ]; do sleep 0.01; done; touch ${out}

rule dummy2_rule
  command = while [ ! -f dummy1_running ]; do sleep 0.01; done; touch ${out}
  pool = sync_pool

rule racing
  command = touch local_running && echo "local content" > ${out}

build dummy1: local
build dummy2: dummy2_rule
build out: racing dummy2

build all: phony dummy1 out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Write remote_done.
			err := os.WriteFile(filepath.Join(dir, "out/siso/remote_done"), nil, 0644)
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
		stats, err = runRacingNinjaTest(t, dir, fakere, func(opt *build.Options) {
			opt.Limits.Local = 1 // Limit local to 1 to force blocking.
		})
		ch <- err
	}()

	// Wait for dummy1 to start and occupy localSema.
	waitForFile(t, filepath.Join(dir, "out/siso/dummy1_running"), 5*time.Second)

	// Wait for remote to fail.
	waitForFile(t, filepath.Join(dir, "out/siso/remote_done"), 5*time.Second)

	// Remote failed, fallback triggered. Siso waits for local to finish.
	// Allow dummy1 to finish so local racer can start.
	writeFile(t, filepath.Join(dir, "out/siso/allow_dummy1"), "")

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that local racer ran.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_running")); err != nil {
		t.Errorf("local racer did not run, but it should have (remote failed and triggered fallback): %v", err)
	}

	// Verify output has local content.
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != "local content\n" {
		t.Errorf("out content = %q; want %q (local content)", string(buf), "local content\n")
	}

	if stats.Local != 3 { // dummy1, dummy2, out (fallback)
		t.Errorf("stats.Local = %d; want 3 (all local)", stats.Local)
	}
	if stats.LocalFallback != 1 {
		t.Errorf("stats.LocalFallback = %d; want 1", stats.LocalFallback)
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
  command = touch local_running && while [ ! -f allow_local ]; do sleep 0.01; done; echo "local content" > ${out} && touch local_done
 
build out: racing in
 
build all: phony out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Wait for local to start.
			waitForFile(t, filepath.Join(dir, "out/siso/local_running"), 5*time.Second)

			// Write remote_done.
			err := os.WriteFile(filepath.Join(dir, "out/siso/remote_done"), nil, 0644)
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

	// Wait for remote to fail.
	waitForFile(t, filepath.Join(dir, "out/siso/remote_done"), 5*time.Second)

	// Allow local to finish.
	writeFile(t, filepath.Join(dir, "out/siso/allow_local"), "")

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// Verify that local racer ran to completion.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_done")); err != nil {
		t.Errorf("local racer did not run to completion, but it should have: %v", err)
	}

	// Verify output has local content.
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != "local content\n" {
		t.Errorf("out content = %q; want %q (local content)", string(buf), "local content\n")
	}

	if stats.Local != 1 {
		t.Errorf("stats.Local = %d; want 1 (out should be local)", stats.Local)
	}
	if stats.LocalFallback != 1 {
		t.Errorf("stats.LocalFallback = %d; want 1", stats.LocalFallback)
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
  command = touch local_running && while [ ! -f remote_done ]; do sleep 0.01; done; echo "local content" > ${out} && touch local_done
 
build out: racing in
 
build all: phony out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			// Wait for local to start.
			waitForFile(t, filepath.Join(dir, "out/siso/local_running"), 5*time.Second)

			// Write remote_done. Local will see this and finish.
			err := os.WriteFile(filepath.Join(dir, "out/siso/remote_done"), nil, 0644)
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
	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_done")); err != nil {
		t.Errorf("local racer did not run to completion, but it should have: %v", err)
	}

	// Verify output has local content.
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != "local content\n" {
		t.Errorf("out content = %q; want %q (local content)", string(buf), "local content\n")
	}

	if stats.Local != 1 {
		t.Errorf("stats.Local = %d; want 1 (out should be local)", stats.Local)
	}
	if stats.LocalFallback != 1 {
		t.Errorf("stats.LocalFallback = %d; want 1", stats.LocalFallback)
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
  command = touch dummy1_local_running && while [ ! -f allow_dummy1_local ]; do sleep 0.01; done; touch ${out}

rule dummy2_rule
  command = while [ ! -f dummy1_local_running ]; do sleep 0.01; done; touch ${out}

rule racing
  command = touch local_running && echo "local content" > ${out}

build dummy1: dummy1 in
build dummy2: dummy2_rule
build out: racing dummy2

build all: phony dummy1 out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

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
				if strings.Contains(arg, "dummy1") {
					isDummy1 = true
					break
				}
			}

			if isDummy1 {
				err = os.WriteFile(filepath.Join(dir, "out/siso/dummy1_running"), nil, 0644)
				if err != nil {
					t.Error(err)
				}
				whileFile := filepath.Join(dir, "out/siso/allow_dummy1")
				for {
					if _, err := os.Stat(whileFile); err == nil {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				return &rpb.ActionResult{
					ExitCode: 0,
					OutputFiles: []*rpb.OutputFile{
						{
							Path:   "dummy1",
							Digest: digest.Empty.Proto(),
						},
					},
				}, nil
			}

			err = os.WriteFile(filepath.Join(dir, "out/siso/remote_running"), nil, 0644)
			if err != nil {
				t.Error(err)
			}
			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "out",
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
	waitForFile(t, filepath.Join(dir, "out/siso/dummy1_running"), 5*time.Second)
	waitForFile(t, filepath.Join(dir, "out/siso/dummy1_local_running"), 5*time.Second)

	// Wait for out's local racer to start and finish.
	waitForFile(t, filepath.Join(dir, "out/siso/local_running"), 5*time.Second)
	waitForFile(t, filepath.Join(dir, "out/siso/out"), 5*time.Second)

	// Now out has finished (local won). We can release dummy1's remote racer.
	// We do not release dummy1's local racer, Siso should cancel/kill it.
	writeFile(t, filepath.Join(dir, "out/siso/allow_dummy1"), "")

	err := <-ch
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_running")); err != nil {
		t.Errorf("local racer did not run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/remote_running")); err == nil {
		t.Errorf("remote racer ran for 'out', but it should have been blocked and cancelled")
	}

	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != "local content\n" {
		t.Errorf("out content = %q; want %q (local content)", string(buf), "local content\n")
	}

	if stats.RacingLocal != 1 {
		t.Errorf("stats.RacingLocal = %d; want 1", stats.RacingLocal)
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
  command = while [ ! -f remote_running ]; do sleep 0.01; done; touch local_running && echo "local content" > ${out} && touch local_done
 
build out: racing in
 
build all: phony out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			err := os.WriteFile(filepath.Join(dir, "out/siso/remote_running"), nil, 0644)
			if err != nil {
				t.Error(err)
			}

			for {
				if _, err := os.Stat(filepath.Join(dir, "out/siso/local_done")); err == nil {
					time.Sleep(50 * time.Millisecond)
					_ = os.WriteFile(filepath.Join(dir, "out/siso/remote_done"), nil, 0644)
					return nil, status.Error(codes.Canceled, "canceled")
				}
				time.Sleep(5 * time.Millisecond)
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

	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_done")); err != nil {
		t.Errorf("local racer did not run to completion: %v", err)
	}

	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != "local content\n" {
		t.Errorf("out content = %q; want %q (local content)", string(buf), "local content\n")
	}

	if stats.RacingLocal != 1 {
		t.Errorf("stats.RacingLocal = %d; want 1", stats.RacingLocal)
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
  command = touch local_running && echo "local content" > ${out} && touch local_done
 
build out: racing in
 
build all: phony out
`)

	writeFile(t, filepath.Join(dir, "out/siso/in"), "input")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(fakere *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			waitForFile(t, filepath.Join(dir, "out/siso/local_running"), 5*time.Second)
			waitForFile(t, filepath.Join(dir, "out/siso/local_done"), 5*time.Second)

			err := os.WriteFile(filepath.Join(dir, "out/siso/remote_done"), nil, 0644)
			if err != nil {
				t.Error(err)
			}

			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "out",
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

	if _, err := os.Stat(filepath.Join(dir, "out/siso/local_done")); err != nil {
		t.Errorf("local racer did not run to completion: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/remote_done")); err != nil {
		t.Errorf("remote racer did not run to completion: %v", err)
	}

	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != "local content\n" {
		t.Errorf("out content = %q; want %q (local content)", string(buf), "local content\n")
	}

	if stats.RacingLocal != 1 {
		t.Errorf("stats.RacingLocal = %d; want 1", stats.RacingLocal)
	}
}
