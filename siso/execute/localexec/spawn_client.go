// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	epb "go.chromium.org/build/siso/execute/proto"
)

// cancelGrace bounds how long Run waits for the helper to report a cancelled
// action's final result. The helper interrupts (SIGINT), waits ~1s, then kills
// (SIGKILL) and replies, so the result normally arrives within a second or two;
// the bound only guards against a wedged helper whose control socket is still
// open (a dead socket fails Run immediately via the readLoop).
const cancelGrace = 10 * time.Second

// spawnReply is one demultiplexed reply for a pending Run: either a marshaled
// rpb.ActionResult (frameResult) or an error (frameError, or a transport failure).
type spawnReply struct {
	err    error
	result []byte
}

// Client is the siso-side handle to a running spawn helper. It multiplexes
// concurrent actions over one socketpair connection, keyed by request id.
type Client struct {
	cmd  *exec.Cmd
	conn *spawnConn

	mu      sync.Mutex
	nextID  uint64
	pending map[uint64]chan spawnReply
	dead    error // set once the connection fails; later Runs fail fast
}

// Launch starts the spawn helper by re-exec'ing executable (the siso binary) as
// `<executable> spawn-helper -conn-fd 3`, handing it one end of a unix
// socketpair as fd 3. It should run while siso's heap is still small so this one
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
	// Put the helper in its own process group (Pgid:0 ⇒ it leads its own group)
	// so a terminal Ctrl-C or a group SIGTERM to siso's foreground group doesn't
	// hit the helper and its action children directly with default disposition,
	// killing them before serve's SIGINT→1s→SIGKILL→reap drain can run. siso then
	// becomes the only driver of the helper's lifecycle: cancellation flows
	// through frameCancel and shutdown through the control socket EOF.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
		pending: make(map[uint64]chan spawnReply),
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
		var reply spawnReply
		switch typ {
		case frameResult:
			reply.result = body
		case frameError:
			// Raw helper-side message; callers (e.g. runLocalViaHelper) add the
			// "spawn helper:" context so it isn't duplicated.
			reply.err = fmt.Errorf("%s", body)
		default:
			continue
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- reply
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
		ch <- spawnReply{err: err}
		delete(c.pending, id)
	}
}

// Run asks the helper to execute req, with the child's stdout/stderr wired to
// the given pipe write ends. It returns the action's ActionResult (with empty
// stdout/stderr, which the caller collects from the pipes). If ctx is cancelled
// the helper interrupts then kills the child, mirroring the direct path.
func (c *Client) Run(ctx context.Context, req *epb.SpawnRequest, stdout, stderr *os.File) (*rpb.ActionResult, error) {
	body, err := proto.Marshal(req)
	if err != nil {
		return nil, err
	}
	ch := make(chan spawnReply, 1)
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
	case reply := <-ch:
		return decodeReply(reply)
	case <-ctx.Done():
		// The helper owns and reaps the child, so it cancels (SIGINT then
		// SIGKILL) and sends the final result; signalling here would risk a
		// pid-reuse race. Best-effort: if send fails the conn is dead and the
		// readLoop will deliver a failure on ch.
		_ = c.conn.send(frameCancel, id, nil, nil)
		select {
		case reply := <-ch:
			return decodeReply(reply)
		case <-time.After(cancelGrace):
			// The helper didn't report back in time (wedged but socket still
			// open). Stop waiting; drop the pending entry so a late reply is
			// discarded rather than blocking forever.
			c.mu.Lock()
			delete(c.pending, id)
			c.mu.Unlock()
			return nil, fmt.Errorf("no response %s after cancel: %w", cancelGrace, ctx.Err())
		}
	}
}

func decodeReply(reply spawnReply) (*rpb.ActionResult, error) {
	if reply.err != nil {
		return nil, reply.err
	}
	ar := &rpb.ActionResult{}
	if err := proto.Unmarshal(reply.result, ar); err != nil {
		return nil, fmt.Errorf("spawn helper: unmarshal action result: %w", err)
	}
	return ar, nil
}
