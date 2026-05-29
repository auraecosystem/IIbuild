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
	"net"
	"os"
	"sync"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/execute"
	epb "go.chromium.org/build/siso/execute/proto"
)

// ServeSpawnHelper runs the helper side of the spawn protocol on the inherited
// socketpair fd connFd. It returns when the connection closes (siso exited) or
// ctx is cancelled. It is invoked by the hidden `spawn-helper` subcommand; siso
// never runs it directly.
func ServeSpawnHelper(ctx context.Context, connFd int) error {
	f := os.NewFile(uintptr(connFd), "spawn-helper-conn")
	conn, err := net.FileConn(f)
	// FileConn dups the fd (close-on-exec) and owns the copy; drop ours so
	// spawned children never inherit the control socket.
	f.Close()
	if err != nil {
		return fmt.Errorf("spawn helper: fileconn(fd %d): %w", connFd, err)
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		conn.Close()
		return fmt.Errorf("spawn helper: unexpected conn type %T", conn)
	}
	return serve(ctx, newSpawnConn(uc))
}

func serve(ctx context.Context, conn *spawnConn) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Unblock recv() if ctx is cancelled (e.g. SIGTERM).
	go func() {
		<-ctx.Done()
		_ = conn.close()
	}()

	var mu sync.Mutex
	inflight := make(map[uint64]context.CancelFunc)
	// wg tracks running action goroutines so we can drain them before returning.
	// Returning ends the spawn-helper subcommand and terminates the process, so
	// we must wait for each cancelled action to actually deliver SIGINT/SIGKILL
	// and reap its child; otherwise the children are orphaned and keep running
	// (and modifying build outputs) after siso is gone.
	var wg sync.WaitGroup

	for {
		typ, id, body, files, err := conn.recv()
		if err != nil {
			// EOF means siso (our parent) is gone, or ctx closed the conn:
			// cancel everything in flight, wait for it to terminate, then exit.
			mu.Lock()
			for _, cf := range inflight {
				cf()
			}
			mu.Unlock()
			closeAll(files)
			wg.Wait()
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		switch typ {
		case frameStart:
			handleStart(ctx, conn, id, body, files, &mu, inflight, &wg)
		case frameCancel:
			mu.Lock()
			if cf := inflight[id]; cf != nil {
				cf()
			}
			mu.Unlock()
			closeAll(files)
		default:
			closeAll(files)
		}
	}
}

// handleStart spawns one action in its own goroutine, reusing run() so the
// helper shares all spawn/wait/cancel/rusage/oom behavior with the direct path.
func handleStart(ctx context.Context, conn *spawnConn, id uint64, body []byte, files []*os.File, mu *sync.Mutex, inflight map[uint64]context.CancelFunc, wg *sync.WaitGroup) {
	fail := func(format string, args ...any) {
		closeAll(files)
		_ = conn.send(frameError, id, fmt.Appendf(nil, format, args...), nil)
	}
	var req epb.SpawnRequest
	if err := proto.Unmarshal(body, &req); err != nil {
		fail("bad request: %v", err)
		return
	}
	if len(req.GetArgs()) == 0 {
		fail("empty args")
		return
	}
	if len(files) != 2 {
		fail("got %d fds, want 2 (stdout, stderr)", len(files))
		return
	}
	stdout, stderr := files[0], files[1]

	// Convert the byte-typed proto fields back to the []string/string the OS exec
	// path uses; string(b) preserves arbitrary bytes (no UTF-8 coercion).
	args := make([]string, len(req.GetArgs()))
	for i, a := range req.GetArgs() {
		args[i] = string(a)
	}
	var env []string
	if e := req.GetEnv(); e != nil {
		env = make([]string, len(e))
		for i, v := range e {
			env[i] = string(v)
		}
	}
	var oomScoreAdj *int
	if req.OomScoreAdj != nil {
		v := int(req.GetOomScoreAdj())
		oomScoreAdj = &v
	}

	cctx, cancel := context.WithCancel(ctx)
	mu.Lock()
	inflight[id] = cancel
	mu.Unlock()

	// wg.Go counts this action (Add(1)) synchronously before launching, so
	// serve's drain (wg.Wait on exit) can't race ahead of a just-spawned action.
	wg.Go(func() {
		// Close our copies of the passed fds once run() returns: the child
		// keeps its own dups, so the client's pipe readers see EOF when the
		// child exits and we drop ours.
		defer stdout.Close()
		defer stderr.Close()
		defer func() {
			mu.Lock()
			delete(inflight, id)
			mu.Unlock()
			cancel()
		}()

		cmd := &execute.Cmd{
			ID:          req.GetId(),
			Args:        args,
			Env:         env,
			WorkDir:     string(req.GetDir()), // WorkspaceRoot empty: Join("", Dir) == Dir
			OOMScoreAdj: oomScoreAdj,
		}
		res, runErr := run(cctx, cmd, stdout, stderr)
		if runErr != nil {
			_ = conn.send(frameError, id, []byte(runErr.Error()), nil)
			return
		}
		// res.StdoutRaw/StderrRaw are intentionally empty here: the child's output
		// streamed straight to the stdout/stderr fds, never through this result
		// frame. The client refills them from the pipe captures (runLocalViaHelper).
		b, err := proto.Marshal(res)
		if err != nil {
			_ = conn.send(frameError, id, []byte("marshal result: "+err.Error()), nil)
			return
		}
		_ = conn.send(frameResult, id, b, nil)
	})
}

func closeAll(files []*os.File) {
	for _, f := range files {
		f.Close()
	}
}
