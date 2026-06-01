// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "go.chromium.org/build/siso/execute/localexec/proto"
	"go.chromium.org/build/siso/o11y/clog"
)

// serverSeq uniquifies server addresses within a single process.
var serverSeq atomic.Uint64

// ServerProcess is a handle to a started localexec-server child process and
// a connected Client.
type ServerProcess struct {
	cmd    *exec.Cmd
	Client *Client

	// exited is closed when the child process exits; waitErr holds the exit
	// error. A single goroutine owns cmd.Wait() so both waitReady (fast-fail
	// on early exit) and Close (graceful stop) can observe exit without
	// racing on a second Wait.
	exited  chan struct{}
	waitErr error
}

// StartServer starts a localexec-server child process and returns a handle
// with a connected Client.
//
// The child runs `<self> localexec-server -addr <addr>`, where addr is a
// per-invocation unique unix socket under os.TempDir() (Windows: a unique
// named pipe). The server forks subprocesses cheaply because it is tiny,
// unlike the main siso process (large VM/RSS makes fork slow on macOS).
func StartServer(ctx context.Context) (*ServerProcess, error) {
	// Under `go test`, os.Executable() is the test binary, which has no
	// localexec-server subcommand: spawning it would re-run the test suite
	// instead of serving (Go's flag parser stops at the positional
	// "localexec-server" arg, so it doesn't even error). Skip the server and
	// let callers fall back to in-process execution.
	if testing.Testing() {
		return nil, nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("localexec: cannot find own executable: %w", err)
	}
	// Unique per call: the same siso process may start more than one server
	// (e.g. manifest rebuild then main build), so PID alone isn't unique.
	id := fmt.Sprintf("%d_%d", os.Getpid(), serverSeq.Add(1))
	addr, err := serverAddr(id)
	if err != nil {
		return nil, err
	}
	c := exec.Command(self, "localexec-server", "-addr", addr)
	// Inherit stderr so server-side glog/clog output is visible.
	c.Stderr = os.Stderr
	if err := c.Start(); err != nil {
		return nil, fmt.Errorf("localexec: failed to start server: %w", err)
	}
	client, err := NewClient(ctx, addr)
	if err != nil {
		_ = c.Process.Kill()
		_ = c.Wait()
		return nil, fmt.Errorf("localexec: failed to connect to server: %w", err)
	}
	sp := &ServerProcess{
		cmd:    c,
		Client: client,
		exited: make(chan struct{}),
	}
	go func() {
		sp.waitErr = sp.cmd.Wait()
		close(sp.exited)
	}()
	// grpc.NewClient is lazy, so probe readiness to surface a child that
	// failed to bind now, instead of on the first compile.
	if err := sp.waitReady(ctx); err != nil {
		_ = sp.Close()
		return nil, err
	}
	clog.Infof(ctx, "localexec: server started pid=%d addr=%s", c.Process.Pid, addr)
	return sp, nil
}

// waitReady probes the server with an empty request until it responds.
//
// The server rejects empty arguments with InvalidArgument, which is itself a
// successful round-trip proving the server is up. A transport error (server
// not yet listening) is retried until the child exits or the deadline passes.
func (sp *ServerProcess) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		select {
		case <-sp.exited:
			// Child died before serving (e.g. os.Executable() can't run the
			// localexec-server subcommand, as in a test binary). Fail fast so
			// the caller can fall back to in-process execution.
			return fmt.Errorf("localexec: server exited during startup: %v", sp.waitErr)
		default:
		}
		pctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err := sp.Client.client.Execute(pctx, &pb.LocalExecRequest{})
		cancel()
		// codes.Unavailable means the server isn't listening yet; retry.
		// Any other outcome (e.g. InvalidArgument for empty args) is a real
		// round-trip and proves the server is up.
		if status.Code(err) != codes.Unavailable {
			return nil
		}
		lastErr = err
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("localexec: server not ready: %w", lastErr)
}

// Close closes the client and stops the server child.
func (sp *ServerProcess) Close() error {
	if sp == nil {
		return nil
	}
	sp.Client.Close()
	if sp.cmd == nil || sp.cmd.Process == nil {
		return nil
	}
	select {
	case <-sp.exited:
		// Already gone.
		return sp.waitErr
	default:
	}
	// Graceful: os.Interrupt -> server GracefulStop. Kill on timeout.
	_ = sp.cmd.Process.Signal(os.Interrupt)
	select {
	case <-sp.exited:
		return sp.waitErr
	case <-time.After(3 * time.Second):
		_ = sp.cmd.Process.Kill()
		<-sp.exited
		return sp.waitErr
	}
}
