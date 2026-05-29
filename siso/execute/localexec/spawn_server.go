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

	"google.golang.org/protobuf/types/known/anypb"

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
			for _, cancelFunc := range inflight {
				cancelFunc()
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
			if cancelFunc := inflight[msg.Id]; cancelFunc != nil {
				cancelFunc()
			}
			mu.Unlock()
		}
	}
}

// errorMsg and resultMsg build the helper -> client reply for action id.
func errorMsg(id uint64, message string) *epb.SpawnMessage {
	return &epb.SpawnMessage{
		Id: id,
		Payload: &epb.SpawnMessage_Error{
			Error: &epb.SpawnError{
				Message: message,
			},
		},
	}
}

func resultMsg(id uint64, actionResult *anypb.Any) *epb.SpawnMessage {
	return &epb.SpawnMessage{
		Id: id,
		Payload: &epb.SpawnMessage_Result{
			Result: &epb.SpawnResult{
				ActionResult: actionResult,
			},
		},
	}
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
			ID:            req.GetId(),
			Args:          req.GetArgs(),
			Env:           req.GetEnv(),
			WorkspaceRoot: req.GetWorkspaceRoot(),
			WorkDir:       req.GetWorkDir(),
			OOMScoreAdj:   oomScoreAdj,
		}

		res, runErr := run(cctx, cmd)
		if runErr != nil {
			_ = conn.send(errorMsg(id, runErr.Error()))
			return
		}
		anyRes, err := anypb.New(res)
		if err != nil {
			_ = conn.send(errorMsg(id, "pack result: "+err.Error()))
			return
		}
		_ = conn.send(resultMsg(id, anyRes))
	})
}
