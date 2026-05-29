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

// spawnHelper launches one helper on first use and reuses it for the build, so
// the large-heap siso never fork()s. A package var so tests can substitute one.
var spawnHelper = sync.OnceValues(launchSpawnHelper)

// errTestNoHelper signals (only under `go test`) that runLocalViaHelper should
// run the action in-process instead of via a helper.
var errTestNoHelper = errors.New("spawn helper not auto-launched under go test")

func launchSpawnHelper() (*Client, error) {
	// Never auto-launch under `go test`: re-exec'ing an arbitrary test binary has
	// no spawn-helper subcommand and would re-run the whole suite (fork bomb).
	if testing.Testing() {
		return nil, errTestNoHelper
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return Launch(exe)
}

// Prewarm starts the spawn helper eagerly during startup, while siso's heap is
// still small so the launch fork is cheap. Best-effort; no-op on non-unix.
func Prewarm(ctx context.Context) {
	if _, err := spawnHelper(); err != nil {
		clog.Warningf(ctx, "spawn helper prewarm: %v", err)
	}
}

// runLocalViaHelper runs cmd through the spawn helper. If the helper can't start
// it fails hard rather than silently fork the large heap (no in-process fallback).
func runLocalViaHelper(ctx context.Context, cmd *execute.Cmd) (*rpb.ActionResult, error) {
	client, err := spawnHelper()
	if errors.Is(err, errTestNoHelper) {
		// Test binaries can't host the helper, so run in-process (test-only path).
		return run(ctx, cmd, cmd.StdoutWriter(), cmd.StderrWriter())
	}
	if err != nil {
		return nil, fmt.Errorf("spawn helper unavailable: %w", err)
	}

	// Pipe the child's stdout/stderr into cmd's buffers; the write ends pass to
	// the helper via SCM_RIGHTS, so output never crosses the control socket.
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
		// Helper failed: an orphaned child may still hold the pipe write ends, so
		// close the read ends to unblock the readers instead of hanging wg.Wait().
		outR.Close()
		errR.Close()
	}
	wg.Wait()
	if runErr != nil {
		return nil, fmt.Errorf("spawn helper: %w", runErr)
	}

	// The helper leaves StdoutRaw/StderrRaw empty (output streamed over the pipes),
	// so fill them from what we captured for callers reading cmd.Stdout()/Stderr().
	res.StdoutRaw = cmd.Stdout()
	res.StderrRaw = cmd.Stderr()
	return res, nil
}

// pump copies one pipe read end into w until EOF, then closes the read end.
func pump(w io.Writer, r *os.File) {
	_, _ = io.Copy(w, r)
	r.Close()
}

// byteSlices converts a []string to the [][]byte a SpawnRequest carries, so
// non-UTF-8 argv/env bytes survive marshaling verbatim.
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
