// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package localexec implements local command execution.
//
// Command spawning normally happens in a separate localexec-server process
// (see manager.go / server.go). The main siso process holds a large VM/RSS
// (hashfs, build graph, etc.), and on macOS fork cost scales with the
// parent's size, making in-process fork+exec extremely slow. A tiny
// dedicated server forks cheaply. This also isolates the main process from
// fork/exec memory pressure (http://b/278658064).
//
// Console actions and callers without a configured server fall back to
// in-process spawning via run().
package localexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/execute"
	epb "go.chromium.org/build/siso/execute/proto"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/sync/semaphore"
	"go.chromium.org/build/siso/ui"
)

// WorkerName is a name used for worker of the cmd in action result.
const WorkerName = "local"

// DefaultExec is the executor used by the package-level Run.
//
// Client starts nil (in-process). SetDefaultClient installs a localexec
// server client once at startup so package-level callers (gccutil/msvcutil
// dep-scans, the sandbox subcommand) route through the server too.
var DefaultExec LocalExec

// SetDefaultClient installs c as the client for DefaultExec.
//
// It is called once at server startup, before any build step runs, so no
// locking is needed (single writer, happens-before any package-level Run).
func SetDefaultClient(c *Client) {
	DefaultExec.Client = c
}

// Run runs cmd with DefaultExec.
func Run(ctx context.Context, cmd *execute.Cmd) error {
	return DefaultExec.Run(ctx, cmd)
}

// LocalExec implements execute.Executor interface that runs commands locally.
//
// If Client is set, non-console commands run in the localexec server.
// Otherwise (or for console commands) they run in-process via run().
type LocalExec struct {
	Client *Client
}

// Run runs a cmd.
func (e LocalExec) Run(ctx context.Context, cmd *execute.Cmd) (err error) {
	ctx, span := trace.NewSpan(ctx, "local-exec")
	defer span.Close(nil)

	var res *rpb.ActionResult
	if e.Client == nil || cmd.Console {
		// in-process: package-level callers without a server, and
		// console commands (siso's terminal/stdin and ui.Printf don't
		// cross a gRPC boundary cleanly).
		res, err = run(ctx, cmd)
	} else {
		res, err = e.Client.Execute(ctx, cmd)
	}
	if err != nil {
		return err
	}
	cmd.SetActionResult(res, false)

	duration := res.ExecutionMetadata.ExecutionCompletedTimestamp.AsTime().Sub(res.ExecutionMetadata.ExecutionStartTimestamp.AsTime())
	clog.Infof(ctx, "localexec: %v duration=%s exit=%d stdout=%d stderr=%d metadata=%s", cmd.Args, duration, res.ExitCode, len(res.StdoutRaw), len(res.StderrRaw), res.ExecutionMetadata)

	if res.ExitCode != 0 {
		return execute.ExitError{ExitCode: int(res.ExitCode)}
	}
	if cmd.HashFS == nil {
		return nil
	}
	// TODO(b/254158307): calculate action digest if cmd is pure?
	// Outputs are recorded here, in the process that holds HashFS (the
	// client/main process), not in the server. Both share the machine and
	// filesystem, and run() does c.Wait() before returning, so the outputs
	// are already on local disk by the time we get here.
	now := time.Now()
	return cmd.RecordOutputsFromLocal(ctx, now)
}

// fix for http://b/278658064 windows: fork/exec: Not enough memory resources are available to process this command.
//
// The real limiter lives in run(), which now executes server-side for the
// hot paths. The main process only forks for console + the no-server
// fallback, so ForkSema.Stat() (read by build/builder.go SemaStats) reports
// the nearly-idle main-process side.
var ForkSema = semaphore.New("fork", runtime.GOMAXPROCS(0))

func run(ctx context.Context, cmd *execute.Cmd) (*rpb.ActionResult, error) {
	if len(cmd.Args) == 0 {
		return nil, fmt.Errorf("no arguments in the command. ID: %s", cmd.ID)
	}
	var done atomic.Bool
	c := exec.CommandContext(ctx, cmd.Args[0], cmd.Args[1:]...)
	c.Cancel = func() error {
		// Cancel is called when interrupted.
		// send interrupt signal, so cmd could perform
		// cleanup task, such as remove temp files.
		// note: it won't send signal on Windows, but
		// cmd would receive CTRL_C_EVENT or CTRL_BREAK_EVENT
		// on console process group?
		// https://github.com/golang/go/issues/6720
		if c.Process == nil {
			clog.Warningf(ctx, "cancel before process start?")
			return errors.New("cancel on not-started process")
		}
		err := c.Process.Signal(os.Interrupt)
		clog.Warningf(ctx, "send interrupt to pid=%d: %v", c.Process.Pid, err)
		// allow 1 second for cleanup task.
		time.Sleep(1 * time.Second)
		if done.Load() {
			return os.ErrProcessDone
		}
		// still running?
		err = c.Process.Kill()
		clog.Warningf(ctx, "send kill to pid=%d: %v", c.Process.Pid, err)
		return err
	}
	c.Env = cmd.Env
	c.Dir = filepath.Join(cmd.WorkspaceRoot, cmd.WorkDir)
	c.Stdout = cmd.StdoutWriter()
	c.Stderr = cmd.StderrWriter()
	var consoleWG sync.WaitGroup
	var consoleCancel func()
	if cmd.Console {
		c.Stdin = os.Stdin

		// newline after siso status line if cmd outputs.
		checkClose := func(f *os.File, s string) {
			err := f.Close()
			if err != nil && !errors.Is(err, fs.ErrClosed) {
				clog.Warningf(ctx, "close %s: %v", s, err)
			}
		}
		stdoutr, stdoutw, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		defer checkClose(stdoutr, "stdout(r)")
		defer checkClose(stdoutw, "stdout(w)")
		stderrr, stderrw, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		defer checkClose(stderrr, "stderr(r)")
		defer checkClose(stderrw, "stderr(w)")

		rctx, cancel := context.WithCancel(ctx)
		defer cancel()
		consoleCancel = func() {
			cancel()
			checkClose(stdoutr, "stdout(r)")
			checkClose(stdoutw, "stdout(w)")
			checkClose(stderrr, "stderr(r)")
			checkClose(stderrw, "stderr(w)")
		}
		consoleOut := func(r io.Reader, w io.Writer, s string) {
			defer consoleWG.Done()
			var buf [1]byte
			n, err := r.Read(buf[:])
			if err != nil {
				clog.Warningf(rctx, "consoleOut %s: read %v", s, err)
				return
			}
			if !cmd.ConsoleOut.Swap(true) {
				fmt.Fprintln(w)
			}
			_, err = w.Write(buf[:n])
			if err != nil {
				clog.Warningf(rctx, "console write %s: %v", s, err)
			}
			_, err = io.Copy(w, r)
			if err != nil && !errors.Is(err, os.ErrClosed) {
				clog.Warningf(rctx, "console copy %s: %v", s, err)
			}
		}

		consoleWG.Add(2)
		go consoleOut(stdoutr, os.Stdout, "stdout")
		go consoleOut(stderrr, os.Stderr, "stderr")

		c.Stdout = io.MultiWriter(stdoutw, c.Stdout)
		c.Stderr = io.MultiWriter(stderrw, c.Stderr)
	}
	s := time.Now()

	var ru *epb.Rusage
	var err error
	err = ForkSema.Do(ctx, func(ctx context.Context) error {
		return c.Start()
	})
	if err == nil {
		if cmd.OOMScoreAdj != nil {
			oomScoreAdj(ctx, c.Process.Pid, *cmd.OOMScoreAdj)
		}
		err = c.Wait()
		done.Store(true)
	}
	if err == nil {
		ru = rusage(c)
	}
	if cmd.Console {
		consoleCancel()
		consoleWG.Wait()
		if ui.IsTerminal() && cmd.ConsoleOut.Load() {
			ui.Default.Printf("\n\n\n\n") // preserve console output from progress report
		}
	}
	e := time.Now()

	code := exitCode(err)

	result := &rpb.ActionResult{
		ExitCode:  code,
		StdoutRaw: cmd.Stdout(),
		StderrRaw: cmd.Stderr(),
		ExecutionMetadata: &rpb.ExecutedActionMetadata{
			Worker:                      WorkerName,
			ExecutionStartTimestamp:     timestamppb.New(s),
			ExecutionCompletedTimestamp: timestamppb.New(e),
		},
	}
	if ru != nil {
		p, err := anypb.New(ru)
		if err != nil {
			clog.Warningf(ctx, "pack rusage: %v", err)
		} else {
			result.ExecutionMetadata.AuxiliaryMetadata = append(result.ExecutionMetadata.AuxiliaryMetadata, p)
		}
	}

	// TODO(b/273423470): track resource usage.

	if code >= 0 {
		err = nil
	}
	return result, err
}

func exitCode(err error) int32 {
	if err == nil {
		return 0
	}
	eerr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return -1
	}
	return int32(eerr.ExitCode())
}
