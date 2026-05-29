// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package spawnhelper

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestMain lets the test binary act as the spawn helper when re-exec'd by Launch
// (as `<testbin> spawn-helper -socket <path> -death-fd <n>`), so the test
// exercises the real cross-process path, including exiting when the test process
// (its parent) dies.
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
		lis, err := Listen(sock)
		if err != nil {
			os.Exit(1)
		}
		if deathFD > 0 {
			go func() {
				WatchParentDeath(deathFD)
				// Mirror the subcommand: clean up our socket dir on parent death.
				_ = os.RemoveAll(filepath.Dir(sock))
				os.Exit(0)
			}()
		}
		_ = Serve(context.Background(), lis)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runCmd(t *testing.T, c *Client, argv ...string) (stdout, stderr string, code int32) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var obuf, ebuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(&obuf, outR); outR.Close() }()
	go func() { defer wg.Done(); _, _ = io.Copy(&ebuf, errR); errR.Close() }()

	res, err := c.Run(context.Background(), Request{Argv: argv, Env: os.Environ()}, nil, outW, errW)
	outW.Close()
	errW.Close()
	wg.Wait()
	if err != nil {
		t.Fatalf("Run(%v): %v", argv, err)
	}
	if res.Rusage == nil {
		t.Errorf("Run(%v): nil rusage", argv)
	}
	return obuf.String(), ebuf.String(), res.ExitCode
}

func TestSpawnHelper(t *testing.T) {
	// The helper exits on its own when this test process dies (parent-death
	// pipe), so there is no stop function to defer.
	client, err := Launch(os.Args[0])
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}

	t.Run("stdout", func(t *testing.T) {
		out, _, code := runCmd(t, client, "/bin/echo", "hello world")
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		if got, want := out, "hello world\n"; got != want {
			t.Errorf("stdout = %q, want %q", got, want)
		}
	})

	t.Run("exit_code", func(t *testing.T) {
		_, _, code := runCmd(t, client, "/bin/sh", "-c", "exit 7")
		if code != 7 {
			t.Errorf("exit code = %d, want 7", code)
		}
	})

	t.Run("stderr", func(t *testing.T) {
		_, errOut, code := runCmd(t, client, "/bin/sh", "-c", "echo oops >&2")
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		if !strings.Contains(errOut, "oops") {
			t.Errorf("stderr = %q, want it to contain %q", errOut, "oops")
		}
	})

	t.Run("relative_path_resolved_against_dir", func(t *testing.T) {
		// A path containing a separator is passed through verbatim by the client
		// (no PATH lookup) and must be resolved by the helper relative to the
		// request's Dir, not siso's cwd. This mirrors a Chromium local action that
		// invokes e.g. ../../third_party/.../clang++ from the out/ directory.
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "prog"), []byte("#!/bin/sh\necho ran-relative\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		var obuf bytes.Buffer
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = io.Copy(&obuf, outR); outR.Close() }()

		req := Request{Path: "./prog", Argv: []string{"./prog"}, Env: os.Environ(), Dir: dir}
		res, err := client.Run(t.Context(), req, nil, outW, nil)
		outW.Close()
		wg.Wait()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.ExitCode != 0 {
			t.Errorf("exit code = %d, want 0", res.ExitCode)
		}
		if got, want := obuf.String(), "ran-relative\n"; got != want {
			t.Errorf("stdout = %q, want %q", got, want)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 0; i < 32; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out, _, code := runCmd(t, client, "/bin/echo", "x")
				if code != 0 || out != "x\n" {
					t.Errorf("concurrent: out=%q code=%d", out, code)
				}
			}()
		}
		wg.Wait()
	})
}
