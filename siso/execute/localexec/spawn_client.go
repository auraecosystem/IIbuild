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
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
)

// Client is the siso-side handle to a running spawn helper. It multiplexes
// concurrent actions over one socketpair connection, keyed by request id.
type Client struct {
	cmd  *exec.Cmd
	conn *spawnConn

	mu      sync.Mutex
	nextID  uint64
	pending map[uint64]chan spawnResult
	dead    error // set once the connection fails; later Runs fail fast
}

// Launch starts the spawn helper by re-exec'ing executable (the siso binary) as
// `<executable> spawn-helper -conn-fd 3`, handing it one end of a unix
// socketpair as fd 3. It must run while siso's heap is still small so this one
// fork is cheap; the helper does all later fork+execs. The helper exits when
// this connection closes (i.e. when siso dies), so there is nothing to stop.
func Launch(executable string) (*Client, error) {
	// Hold ForkLock and set close-on-exec so a concurrent fork+exec elsewhere in
	// siso doesn't inherit these fds. In particular, without CLOEXEC the helper
	// itself would inherit our end of the pair, keeping the peer open so the
	// helper's reads never see EOF when siso dies. The child's end reaches the
	// helper via ExtraFiles below, which clears CLOEXEC on the inherited copy.
	syscall.ForkLock.RLock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		syscall.ForkLock.RUnlock()
		return nil, fmt.Errorf("spawn helper: socketpair: %w", err)
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	syscall.ForkLock.RUnlock()

	parent := os.NewFile(uintptr(fds[0]), "spawn-helper-parent")
	child := os.NewFile(uintptr(fds[1]), "spawn-helper-child")
	// Drop our copy of the child's end after starting the helper: if siso kept
	// it open, siso's own conn would never see EOF when the helper died.
	defer child.Close()

	cmd := exec.Command(executable, "spawn-helper", "-conn-fd", "3")
	cmd.Stdout = os.Stderr // helper diagnostics go to siso's stderr
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{child} // becomes fd 3 in the helper
	if err := cmd.Start(); err != nil {
		parent.Close()
		return nil, fmt.Errorf("spawn helper: start: %w", err)
	}

	// net.FileConn dups the fd (close-on-exec) and owns the copy; drop ours.
	conn, err := net.FileConn(parent)
	parent.Close()
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("spawn helper: fileconn: %w", err)
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		conn.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("spawn helper: unexpected conn type %T", conn)
	}
	c := &Client{
		cmd:     cmd,
		conn:    newSpawnConn(uc),
		pending: make(map[uint64]chan spawnResult),
	}
	go c.readLoop()
	return c, nil
}

// readLoop demultiplexes result frames to the waiting Run calls until the
// connection fails (e.g. the helper exits), at which point all pending and
// future Runs fail.
func (c *Client) readLoop() {
	for {
		typ, id, body, files, err := c.conn.recv()
		for _, f := range files {
			f.Close() // replies never carry fds
		}
		if err != nil {
			c.failAll(err)
			return
		}
		if typ != frameResult {
			continue
		}
		var res spawnResult
		if uerr := json.Unmarshal(body, &res); uerr != nil {
			c.failAll(fmt.Errorf("spawn helper: bad result frame: %w", uerr))
			return
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- res
		}
	}
}

func (c *Client) failAll(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead == nil {
		c.dead = err
	}
	for id, ch := range c.pending {
		ch <- spawnResult{Err: err.Error()}
		delete(c.pending, id)
	}
}

// Run asks the helper to execute req, with the child's stdout/stderr wired to
// the given pipe write ends. It returns the action's ActionResult (with empty
// stdout/stderr, which the caller collects from the pipes). If ctx is cancelled
// the helper interrupts then kills the child, mirroring the direct path.
func (c *Client) Run(ctx context.Context, req spawnRequest, stdout, stderr *os.File) (*rpb.ActionResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ch := make(chan spawnResult, 1)
	c.mu.Lock()
	if c.dead != nil {
		c.mu.Unlock()
		return nil, c.dead
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	c.mu.Unlock()

	fds := []int{int(stdout.Fd()), int(stderr.Fd())}
	if err := c.conn.send(frameStart, id, body, fds); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case res := <-ch:
		return decodeResult(res)
	case <-ctx.Done():
		// The helper owns and reaps the child, so it cancels (SIGINT then
		// SIGKILL) and sends the final result; signalling here would risk a
		// pid-reuse race. Best-effort: if send fails the conn is dead and the
		// readLoop will deliver a failure on ch.
		_ = c.conn.send(frameCancel, id, nil, nil)
		return decodeResult(<-ch)
	}
}

func decodeResult(res spawnResult) (*rpb.ActionResult, error) {
	if res.Err != "" {
		return nil, errors.New(res.Err)
	}
	ar := &rpb.ActionResult{}
	if err := proto.Unmarshal(res.Result, ar); err != nil {
		return nil, fmt.Errorf("spawn helper: unmarshal action result: %w", err)
	}
	return ar, nil
}
