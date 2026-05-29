// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/execute"
)

// spawnHelper lazily launches one spawn helper on first use and reuses it for
// the rest of the build, so the large-heap siso process never fork()s for local
// actions. The helper exits when siso does (its control socket EOFs), so there
// is nothing to stop.
//
// It is a package var so the localexec tests can substitute a helper they
// launch themselves (see TestMain); production always uses launchSpawnHelper.
var spawnHelper = sync.OnceValues(launchSpawnHelper)

func launchSpawnHelper() (*Client, error) {
	// Never auto-launch under `go test`: os.Executable() is the test binary,
	// which has no spawn-helper subcommand, so re-exec'ing it would re-run the
	// whole test suite — a fork bomb. The localexec tests, whose own binary
	// does dispatch spawn-helper, launch a helper explicitly and override
	// spawnHelper; every other test binary falls back to direct exec.
	if testing.Testing() {
		return nil, errors.New("spawn helper not auto-launched under go test")
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return Launch(exe)
}

// runLocalViaHelper runs cmd through the spawn helper, falling back to in-process
// exec if the helper could not be started. Console actions never reach here; the
// caller runs them in-process (see LocalExec.Run).
func runLocalViaHelper(ctx context.Context, cmd *execute.Cmd) (*rpb.ActionResult, error) {
	client, err := spawnHelper()
	if err != nil {
		// The helper is launched once and reused for the whole build, so a
		// failure here is an early, low-load, systemic problem (e.g. siso can't
		// re-exec itself), not a transient blip. Fail loudly rather than
		// silently downgrading every action to the heap-COW-marking fork() the
		// helper exists to avoid.
		return nil, fmt.Errorf("spawn helper unavailable: %w", err)
	}

	// Pipe the child's stdout/stderr straight into the cmd's buffers. The write
	// ends are passed to the helper via SCM_RIGHTS; output never crosses the
	// control socket.
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, err
	}
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = io.Copy(cmd.StdoutWriter(), outR); outR.Close() })
	wg.Go(func() { _, _ = io.Copy(cmd.StderrWriter(), errR); errR.Close() })

	req := spawnRequest{
		ID:          cmd.ID,
		Args:        cmd.Args,
		Env:         cmd.Env,
		Dir:         filepath.Join(cmd.WorkspaceRoot, cmd.WorkDir),
		OOMScoreAdj: cmd.OOMScoreAdj,
	}
	res, runErr := client.Run(ctx, req, outW, errW)
	// Drop our write ends so the readers see EOF once the child (the last
	// holder) has exited.
	outW.Close()
	errW.Close()
	wg.Wait()
	if runErr != nil {
		return nil, fmt.Errorf("spawn helper: %w", runErr)
	}
	// run() left stdout/stderr empty (they streamed over the pipes); fill them
	// from what we captured so callers reading cmd.Stdout()/Stderr() still work.
	res.StdoutRaw = cmd.Stdout()
	res.StderrRaw = cmd.Stderr()
	return res, nil
}
