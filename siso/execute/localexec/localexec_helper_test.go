// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/execute/localexec/spawnhelper"
)

// TestMain lets the test binary act as the spawn helper when re-exec'd by
// spawnhelper.Launch (as `<testbin> spawn-helper -socket <path> -death-fd <n>`),
// so runLocalViaHelper exercises the real cross-process path.
func TestMain(m *testing.M) {
	for i, a := range os.Args {
		if a != "spawn-helper" {
			continue
		}
		sock, deathFD := "", 0
		for j := i + 1; j < len(os.Args)-1; j++ {
			switch os.Args[j] {
			case "-socket":
				sock = os.Args[j+1]
			case "-death-fd":
				deathFD, _ = strconv.Atoi(os.Args[j+1])
			}
		}
		lis, err := spawnhelper.Listen(sock)
		if err != nil {
			os.Exit(1)
		}
		if deathFD > 0 {
			go func() {
				spawnhelper.WatchParentDeath(deathFD)
				_ = os.RemoveAll(filepath.Dir(sock))
				os.Exit(0)
			}()
		}
		_ = spawnhelper.Serve(context.Background(), lis)
		os.Exit(0)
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
			res, handled, err := runLocalViaHelper(t.Context(), cmd)
			if !handled {
				t.Fatalf("runLocalViaHelper handled=false, want true (err=%v)", err)
			}
			if err != nil {
				t.Fatalf("runLocalViaHelper: %v", err)
			}
			if res.ExitCode != 0 {
				t.Errorf("exit code = %d, want 0; stderr=%q", res.ExitCode, cmd.Stderr())
			}
		})
	}
}
