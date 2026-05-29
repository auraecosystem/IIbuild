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
// socketpair fd, returning when the connection closes (siso exited) or ctx ends.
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
	// wg tracks running actions so we drain them before returning (which ends the
	// process); otherwise cancelled children are orphaned and keep modifying outputs.
	var wg sync.WaitGroup

	for {
		msg, err := conn.recv()
		if err != nil {
			// EOF means siso (our parent) is gone, or ctx closed the conn:
			// cancel everything in flight, wait for it to terminate, then exit.
			mu.Lock()
			for _, cf := range inflight {
				cf()
			}
			mu.Unlock()
			wg.Wait()
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		switch msg.Payload.(type) {
		case *epb.SpawnMessage_Start:
			handleStart(ctx, conn, msg.Id, msg.GetStart(), &mu, inflight, &wg)
		case *epb.SpawnMessage_Cancel:
			mu.Lock()
			if cf := inflight[msg.Id]; cf != nil {
				cf()
			}
			mu.Unlock()
		}
	}
}

// errorMsg and resultMsg build the helper -> client reply for action id.
func errorMsg(id uint64, message string) *epb.SpawnMessage {
	return &epb.SpawnMessage{Id: id, Payload: &epb.SpawnMessage_Error{Error: &epb.SpawnError{Message: message}}}
}

func resultMsg(id uint64, actionResult []byte) *epb.SpawnMessage {
	return &epb.SpawnMessage{Id: id, Payload: &epb.SpawnMessage_Result{Result: &epb.SpawnResult{ActionResult: actionResult}}}
}

// handleStart spawns one action in its own goroutine, reusing run() so the
// helper shares all spawn/wait/cancel/rusage/oom behavior with the direct path.
func handleStart(ctx context.Context, conn *spawnConn, id uint64, req *epb.SpawnRequest, mu *sync.Mutex, inflight map[uint64]context.CancelFunc, wg *sync.WaitGroup) {
	fail := func(format string, args ...any) {
		_ = conn.send(errorMsg(id, fmt.Sprintf(format, args...)))
	}
	if len(req.GetArgs()) == 0 {
		fail("empty args")
		return
	}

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
		// Buffer the child's output in cmd, then return it inline in the result
		// (run() fills StdoutRaw/StderrRaw from cmd.Stdout()/Stderr()). capOutput
		// keeps each stream bounded so a runaway action can't flood siso's memory.
		res, runErr := run(cctx, cmd)
		if runErr != nil {
			_ = conn.send(errorMsg(id, runErr.Error()))
			return
		}
		res.StdoutRaw = capOutput(res.StdoutRaw)
		res.StderrRaw = capOutput(res.StderrRaw)
		b, err := proto.Marshal(res)
		if err != nil {
			_ = conn.send(errorMsg(id, "marshal result: "+err.Error()))
			return
		}
		_ = conn.send(resultMsg(id, b))
	})
}

// maxOutputBytes caps each of stdout/stderr the helper returns inline. Output is
// almost always tiny; this only trims pathological dumps so they can't flood logs
// or balloon siso's memory, and stays well above real diagnostics / deps=msvc
// /showIncludes output. A var (not const) so tests can shrink it.
var maxOutputBytes = 16 << 20

// capOutput returns b unchanged within the cap, else its first+last half joined
// by a truncation marker (head keeps the first errors, tail the final summary).
func capOutput(b []byte) []byte {
	if len(b) <= maxOutputBytes {
		return b
	}
	half := maxOutputBytes / 2
	marker := fmt.Appendf(nil, "\n\n...[%d bytes truncated by spawn helper]...\n\n", len(b)-2*half)
	out := make([]byte, 0, 2*half+len(marker))
	out = append(out, b[:half]...)
	out = append(out, marker...)
	return append(out, b[len(b)-half:]...)
}
