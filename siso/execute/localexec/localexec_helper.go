// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/execute/localexec/spawnhelper"
	epb "go.chromium.org/build/siso/execute/proto"
	"go.chromium.org/build/siso/o11y/clog"
)

// spawnHelper lazily starts a single spawn-helper subprocess on first use and
// reuses it for the rest of the build, so the large-heap siso process never
// fork()s for local actions. The helper exits when siso does (via the
// parent-death pipe in package spawnhelper), so there is nothing to stop.
//
// On Darwin this avoids the macOS 26.4 COW page-fault contention that ~doubles
// build time; on every unix it avoids repeatedly fork()ing a multi-GB heap.
var spawnHelper = sync.OnceValues(func() (*spawnhelper.Client, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return spawnhelper.Launch(exe)
})

// runLocalViaHelper runs cmd through the spawn helper. handled is false when the
// helper does not handle this command (console actions, or the helper could not
// be started), in which case the caller falls back to direct exec.
func runLocalViaHelper(ctx context.Context, cmd *execute.Cmd) (res *rpb.ActionResult, handled bool, err error) {
	if cmd.Console {
		// Console actions need real stdin and output teed to the terminal; they
		// are rare, so the direct path handles them (see localexec.go).
		return nil, false, nil
	}
	client, err := spawnHelper()
	if err != nil {
		// The helper could not be started; fall back to direct exec so the build
		// still proceeds (degraded: this fork() COW-marks the heap).
		clog.Warningf(ctx, "localexec: spawn-helper unavailable, using direct exec: %v", err)
		return nil, false, nil
	}

	// os.StartProcess (used by the helper) does not search PATH, so for a bare
	// command name we resolve it here against siso's PATH, exactly as
	// exec.Command does in the direct path. A name that already contains a path
	// separator is left untouched: exec.Command would use it verbatim too, and
	// the helper resolves it relative to the action's working directory (Dir)
	// when it execs. Resolving such a relative path here instead would stat it
	// against siso's cwd (not Dir) and fail for actions like Chromium's
	// ../../third_party/llvm-build/.../clang++.
	argv0 := cmd.Args[0]
	if !strings.Contains(argv0, "/") {
		resolved, err := exec.LookPath(argv0)
		if err != nil {
			return nil, true, fmt.Errorf("spawn helper: lookpath %q: %w", argv0, err)
		}
		argv0 = resolved
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, false, nil // fall back to direct exec
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, false, nil
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(cmd.StdoutWriter(), outR); outR.Close() }()
	go func() { defer wg.Done(); _, _ = io.Copy(cmd.StderrWriter(), errR); errR.Close() }()

	req := spawnhelper.Request{
		Path:        argv0,
		Argv:        cmd.Args,
		Env:         cmd.Env,
		Dir:         filepath.Join(cmd.WorkspaceRoot, cmd.WorkDir),
		OOMScoreAdj: cmd.OOMScoreAdj,
	}

	// No ForkSema here: ForkSema throttles fork() of siso's large heap. The
	// helper path fork()s siso only once, to launch the helper (see
	// spawnhelper.Launch, done while the heap is still small); after that every
	// local action is fork()ed by the small-heap helper instead. Local process
	// concurrency is already bounded upstream by the local execution limits
	// (localexec/fastlocal/startlocal). client.Run blocks until the child exits,
	// so gating it with ForkSema would additionally cap running local processes
	// at GOMAXPROCS and serialize long-running actions.
	s := time.Now()
	result, runErr := client.Run(ctx, req, nil, outW, errW)
	// Drop our copies of the pipe write ends so the readers see EOF once the
	// child (the only remaining holder) has exited.
	outW.Close()
	errW.Close()
	wg.Wait()
	e := time.Now()

	if runErr != nil {
		// Transport/start failure: report as an execution error, matching the
		// direct path's behaviour when c.Start() fails.
		return nil, true, fmt.Errorf("spawn helper: %w", runErr)
	}

	out := &rpb.ActionResult{
		ExitCode:  result.ExitCode,
		StdoutRaw: cmd.Stdout(),
		StderrRaw: cmd.Stderr(),
		ExecutionMetadata: &rpb.ExecutedActionMetadata{
			Worker:                      WorkerName,
			ExecutionStartTimestamp:     timestamppb.New(s),
			ExecutionCompletedTimestamp: timestamppb.New(e),
		},
	}
	if result.Rusage != nil {
		ru := &epb.Rusage{
			MaxRss:  result.Rusage.MaxRSS,
			Majflt:  result.Rusage.Majflt,
			Inblock: result.Rusage.Inblock,
			Oublock: result.Rusage.Oublock,
			Utime:   durationpb.New(time.Duration(result.Rusage.UtimeNanos)),
			Stime:   durationpb.New(time.Duration(result.Rusage.StimeNanos)),
		}
		if p, perr := anypb.New(ru); perr == nil {
			out.ExecutionMetadata.AuxiliaryMetadata = append(out.ExecutionMetadata.AuxiliaryMetadata, p)
		}
	}
	return out, true, nil
}
