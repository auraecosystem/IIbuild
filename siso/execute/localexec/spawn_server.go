// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/execute"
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

	for {
		typ, id, body, files, err := conn.recv()
		if err != nil {
			// EOF means siso (our parent) is gone, or ctx closed the conn:
			// cancel everything in flight and exit.
			mu.Lock()
			for _, cf := range inflight {
				cf()
			}
			mu.Unlock()
			closeAll(files)
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		switch typ {
		case frameStart:
			handleStart(ctx, conn, id, body, files, &mu, inflight)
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
func handleStart(ctx context.Context, conn *spawnConn, id uint64, body []byte, files []*os.File, mu *sync.Mutex, inflight map[uint64]context.CancelFunc) {
	fail := func(format string, args ...any) {
		closeAll(files)
		b, _ := json.Marshal(spawnResult{Err: fmt.Sprintf(format, args...)})
		_ = conn.send(frameResult, id, b, nil)
	}
	var req spawnRequest
	if err := json.Unmarshal(body, &req); err != nil {
		fail("spawn helper: bad request: %v", err)
		return
	}
	if len(req.Args) == 0 {
		fail("spawn helper: empty args")
		return
	}
	if len(files) != 2 {
		fail("spawn helper: got %d fds, want 2 (stdout, stderr)", len(files))
		return
	}
	stdout, stderr := files[0], files[1]

	cctx, cancel := context.WithCancel(ctx)
	mu.Lock()
	inflight[id] = cancel
	mu.Unlock()

	go func() {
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
			ID:          req.ID,
			Args:        req.Args,
			Env:         req.Env,
			WorkDir:     req.Dir, // WorkspaceRoot empty: Join("", Dir) == Dir
			OOMScoreAdj: req.OOMScoreAdj,
		}
		res, runErr := run(cctx, cmd, stdout, stderr)

		var sr spawnResult
		if runErr != nil {
			sr.Err = runErr.Error()
		}
		if res != nil {
			if b, merr := proto.Marshal(res); merr == nil {
				sr.Result = b
			} else if sr.Err == "" {
				sr.Err = fmt.Sprintf("spawn helper: marshal result: %v", merr)
			}
		}
		b, _ := json.Marshal(sr)
		_ = conn.send(frameResult, id, b, nil)
	}()
}

func closeAll(files []*os.File) {
	for _, f := range files {
		f.Close()
	}
}
