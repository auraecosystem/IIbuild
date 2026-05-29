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
	epb "go.chromium.org/build/siso/execute/proto"
	"go.chromium.org/build/siso/o11y/clog"
)

// spawnHelper launches one spawn helper on first use (or eagerly via Prewarm)
// and reuses it for the rest of the build, so the large-heap siso process never
// fork()s for local actions. The helper exits when siso does (its control socket
// EOFs), so there is nothing to stop.
//
// It is a package var so the localexec tests can substitute a helper they
// launch themselves (see TestMain); production always uses launchSpawnHelper.
var spawnHelper = sync.OnceValues(launchSpawnHelper)

// errTestNoHelper is returned by launchSpawnHelper under `go test`. It is the
// signal for runLocalViaHelper to run the action in-process instead; it is never
// produced in production, so the fail-hard path there is unaffected.
var errTestNoHelper = errors.New("spawn helper not auto-launched under go test")

func launchSpawnHelper() (*Client, error) {
	// Never auto-launch under `go test`: for an arbitrary test binary
	// os.Executable() has no spawn-helper subcommand, so re-exec'ing it re-runs
	// the whole test suite, causing a fork bomb. This package's own TestMain is
	// the exception — it dispatches the spawn-helper subcommand and substitutes
	// spawnHelper with a real cross-process helper — but any other package that
	// calls localexec.Run under test relies on this guard and then falls back to
	// in-process exec in runLocalViaHelper.
	if testing.Testing() {
		return nil, errTestNoHelper
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return Launch(exe)
}

// Prewarm starts the spawn helper eagerly. Call it early in startup, while
// siso's heap is still small, so the one fork that launches it is cheap and the
// first local action does not pay the launch latency. It only blocks for the
// fork+exec (the helper then initializes on its own). It is best-effort: a
// failure here is logged, and the same failure resurfaces (fatally) when the
// first local action tries to use the helper. No-op on non-unix.
func Prewarm(ctx context.Context) {
	if _, err := spawnHelper(); err != nil {
		clog.Warningf(ctx, "spawn helper prewarm: %v", err)
	}
}

// runLocalViaHelper runs cmd through the spawn helper. If the helper cannot be
// started it returns an error and the action fails: there is deliberately no
// in-process fallback (we fail hard rather than silently fork the large heap).
// Console actions never reach here; the caller runs them in-process (see
// LocalExec.Run).
func runLocalViaHelper(ctx context.Context, cmd *execute.Cmd) (*rpb.ActionResult, error) {
	client, err := spawnHelper()
	if errors.Is(err, errTestNoHelper) {
		// A test binary can't host the spawn helper (re-exec'ing it would re-run
		// the suite), so run in-process. This only happens under `go test`;
		// production fails hard below instead.
		return run(ctx, cmd, cmd.StdoutWriter(), cmd.StderrWriter())
	}
	if err != nil {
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
	// StdoutWriter()/StderrWriter() (the pump destinations) reset cmd's output
	// buffers; the matching cmd.Stdout()/Stderr() reads happen after wg.Wait().
	wg.Go(func() { pump(cmd.StdoutWriter(), outR) })
	wg.Go(func() { pump(cmd.StderrWriter(), errR) })

	var oomScoreAdj *int32
	if cmd.OOMScoreAdj != nil {
		v := int32(*cmd.OOMScoreAdj)
		oomScoreAdj = &v
	}
	req := &epb.SpawnRequest{
		Id:          cmd.ID,
		Args:        byteSlices(cmd.Args),
		Env:         byteSlices(cmd.Env),
		Dir:         []byte(filepath.Join(cmd.WorkspaceRoot, cmd.WorkDir)),
		OomScoreAdj: oomScoreAdj,
	}
	res, runErr := client.Run(ctx, req, outW, errW)

	// Drop our write ends so the readers see EOF once the child (the last
	// holder) has exited.
	outW.Close()
	errW.Close()
	if runErr != nil {
		// The helper failed (e.g. it died mid-action). A child may have been
		// orphaned and still hold the pipe write ends, so the readers would
		// never see EOF; close the read ends to unblock them instead of letting
		// wg.Wait() hang.
		outR.Close()
		errR.Close()
	}
	wg.Wait()
	if runErr != nil {
		return nil, fmt.Errorf("spawn helper: %w", runErr)
	}

	// The helper leaves res.StdoutRaw/StderrRaw empty (output streamed over the
	// pipe fds, not the result frame); fill them from what we captured so callers
	// reading cmd.Stdout()/Stderr() still work.
	res.StdoutRaw = cmd.Stdout()
	res.StderrRaw = cmd.Stderr()
	return res, nil
}

// pump copies the child's output from one pipe read end into the cmd's
// corresponding output writer until EOF, then closes the read end. It is the
// body of each output-forwarding goroutine in runLocalViaHelper.
func pump(w io.Writer, r *os.File) {
	_, _ = io.Copy(w, r)
	r.Close()
}

// byteSlices converts a []string (argv or env) to the [][]byte a SpawnRequest
// carries, so non-UTF-8 bytes survive marshaling verbatim rather than being
// coerced to U+FFFD (which JSON would have done).
func byteSlices(ss []string) [][]byte {
	if ss == nil {
		return nil
	}
	bs := make([][]byte, len(ss))
	for i, s := range ss {
		bs[i] = []byte(s)
	}
	return bs
}
