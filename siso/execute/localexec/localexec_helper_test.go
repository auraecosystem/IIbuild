// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"go.chromium.org/build/siso/execute"
)

// TestMain lets the test binary act as the spawn helper when re-exec'd by
// Launch (as `<testbin> spawn-helper -conn-fd <n>`), so runLocalViaHelper
// exercises the real cross-process path, including exiting when the test
// process (its parent) dies.
func TestMain(m *testing.M) {
	for i, a := range os.Args {
		if a != "spawn-helper" {
			continue
		}
		connFD := 0
		for j := i + 1; j < len(os.Args)-1; j++ {
			if os.Args[j] == "-conn-fd" {
				connFD, _ = strconv.Atoi(os.Args[j+1])
			}
		}
		_ = ServeSpawnHelper(context.Background(), connFD)
		os.Exit(0)
	}
	// Production refuses to auto-launch the helper under `go test`
	// (launchSpawnHelper), so launch one explicitly for the helper-path tests.
	// This binary does dispatch the spawn-helper subcommand (above), so the
	// re-exec is safe here.
	exe, err := os.Executable()
	if err == nil {
		if c, lerr := Launch(exe); lerr == nil {
			spawnHelper = func() (*Client, error) { return c, nil }
		}
	}
	os.Exit(m.Run())
}

// TestRunLocalViaHelperExecutableLookup checks how runLocalViaHelper resolves
// cmd.Args[0]: a bare name is looked up on PATH (matching exec.Command), while a
// path that contains a separator is passed through verbatim and resolved by the
// helper relative to the action's working directory (WorkspaceRoot/WorkDir). The
// latter is the common Chromium case (e.g. ../../third_party/.../clang++ run from
// out/) that a blanket exec.LookPath against siso's cwd would break.
func TestRunLocalViaHelperExecutableLookup(t *testing.T) {
	ws := t.TempDir()
	// Put the program in a subdirectory so the action runs it via a relative path
	// that only resolves correctly against WorkDir, not siso's cwd.
	if err := os.MkdirAll(filepath.Join(ws, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "prog"), []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		// argv0 contains a separator → passed through, resolved relative to WorkDir
		// (out/), so ../prog points at ws/prog.
		{name: "relative_with_separator", args: []string{"../prog"}},
		// bare name → resolved on PATH; /bin/sh is reachable everywhere we run.
		{name: "bare_name_on_path", args: []string{"true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &execute.Cmd{
				Args:          tc.args,
				Env:           os.Environ(),
				WorkspaceRoot: ws,
				WorkDir:       "out",
			}
			res, err := runLocalViaHelper(t.Context(), cmd)
			if err != nil {
				t.Fatalf("runLocalViaHelper: %v", err)
			}
			if res.ExitCode != 0 {
				t.Errorf("exit code = %d, want 0; stderr=%q", res.ExitCode, cmd.Stderr())
			}
		})
	}
}

// TestRunLocalViaHelperUnavailable checks that when the spawn helper cannot be
// started, runLocalViaHelper returns an error rather than silently downgrading
// the build to the direct fork+exec path.
func TestRunLocalViaHelperUnavailable(t *testing.T) {
	orig := spawnHelper
	t.Cleanup(func() { spawnHelper = orig })
	spawnHelper = func() (*Client, error) {
		return nil, errors.New("simulated launch failure")
	}

	cmd := &execute.Cmd{
		Args:          []string{"true"},
		Env:           os.Environ(),
		WorkspaceRoot: t.TempDir(),
	}
	res, err := runLocalViaHelper(t.Context(), cmd)
	if err == nil {
		t.Errorf("err = nil, want non-nil (helper unavailable)")
	}
	if res != nil {
		t.Errorf("res = %v, want nil", res)
	}
}
