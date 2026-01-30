// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"go.chromium.org/build/siso/sync/lockfile"
)

// Client represents a connection to the daemon server.
type Client struct {
	conn      net.Conn
	cToS      io.WriteCloser
	sToC      io.ReadCloser
	pid       int
	serverPid int
}

func processExists(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Go documentation:
	// On Unix systems, FindProcess always succeeds and returns a Process for
	// the given pid, regardless of whether the process exists. To test
	// whether the process actually exists, see whether
	// p.Signal(syscall.Signal(0)) reports an error.
	if runtime.GOOS != "windows" {
		return p.Signal(syscall.Signal(0)) == nil
	}
	return true
}

func fileExists(filename string) bool {
	info, err := os.Stat(filename)
	if os.IsNotExist(err) {
		return false
	}
	return !info.IsDir()
}

func connect(socketPath string, update func(string)) (*net.UnixConn, error) {
	impl := func() (*net.UnixConn, error) {
		if !fileExists(socketPath) {
			ch, err := startServer(socketPath)
			if err != nil {
				log.Printf("Failed to start server: %v", err)
				return nil, err // Return error if startServer failed
			}
			select {
			case <-ch:
			case <-time.After(3 * time.Second):
				update(fmt.Sprintf("Not created a socket %s", socketPath))
				return nil, fmt.Errorf("Server has not created a socket %s after 3 seconds", socketPath)
			}
		}

		var err error
		var netConn net.Conn
		for i := 0; i < 3; i++ {
			netConn, err = net.Dial("unix", socketPath)
			if err == nil {
				conn, ok := netConn.(*net.UnixConn)
				if !ok {
					netConn.Close()
					return nil, fmt.Errorf("connection is not a UnixConn")
				}
				return conn, nil
			}
			update(fmt.Sprintf("Failed to connect to %s (attempt %d): %v", socketPath, i+1, err))
			time.Sleep(50 * time.Millisecond)
		}
		return nil, fmt.Errorf("failed to connect to server at %s: %w", socketPath, err)
	}
	l, err := lockfile.New(socketPath + ".lock")
	if err != nil {
		return nil, err
	}
	l.Lock()
	defer l.Unlock()
	conn, err := impl()
	if err != nil {
		// It was probably left lying around by a server that died.
		// Remove the socket file and try and start the server ourselves.
		os.Remove(socketPath)
		conn, err = impl()
		if err != nil {
			return nil, err
		}
	}
	return conn, err
}

// NewClient establishes a connection to the server and prepares for FD passing.
func NewClient(socketPath string, request any, update func(string)) (*Client, error) {
	conn, err := connect(socketPath, update)
	if err != nil {
		return nil, err
	}

	c := &Client{
		conn: conn,
		pid:  os.Getpid(),
	}
	needsClose := true
	defer func() {
		if needsClose {
			c.Close()
		}
	}()

	cToSRead, cToSWrite, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("failed to create request pipe: %w", err)
	}
	c.cToS = cToSWrite

	sToCRead, sToCWrite, err := os.Pipe()
	if err != nil {
		cToSWrite.Close()
		cToSRead.Close()
		return nil, fmt.Errorf("failed to create s2c pipe: %w", err)
	}
	c.sToC = sToCRead

	fds := passedFds{
		Stdin:  uintptr(os.Stdin.Fd()),
		Stdout: uintptr(os.Stdout.Fd()),
		Stderr: uintptr(os.Stderr.Fd()),
		CToS:   uintptr(cToSRead.Fd()),
		SToC:   uintptr(sToCWrite.Fd()),
	}

	if err := SendFDs(conn, fds); err != nil {
		cToSWrite.Close()
		cToSRead.Close()
		sToCRead.Close()
		sToCWrite.Close()
		return nil, fmt.Errorf("SendFDs failed: %w", err)
	}
	cToSRead.Close()
	sToCWrite.Close()

	req, err := newRunRequest(request)
	if err != nil {
		return nil, err
	}
	req.Pid = c.pid

	if err := WriteMsg(c.cToS, req); err != nil {
		return nil, err
	}

	for {
		msg, err := readKnownMsg[runStarting](c.sToC)
		c.serverPid = msg.ServerPid
		if err != nil {
			return nil, fmt.Errorf("failed to read RunStarting: %w", err)
		}

		if msg.VersionMismatch {
			update("Server version mismatch, restarting server...")
			time.Sleep(250 * time.Millisecond)
			needsClose = false
			c.Close()
			return NewClient(socketPath, request, update)
		}

		if msg.Owner == c.pid {
			update(fmt.Sprintf("Connected to server process %d", c.serverPid))
			break
		}
		update(fmt.Sprintf("Waiting for server to finish request from PID %d", msg.Owner))
	}

	needsClose = false
	return c, nil
}

func (c *Client) Run() int {
	defer c.Close()

	sigChan := make(chan os.Signal, 100)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		for sig := range sigChan {
			if sig == syscall.Signal(0) {
				return
			}
			log.Printf("Client received signal: %v", sig)
			signalReq := &signalRequest{Signal: sig.(syscall.Signal)}

			if err := WriteMsg(c.cToS, signalReq); err != nil {
				log.Printf("Error forwarding signal %v to daemon: %v", sig, err)
			}

			if sig == syscall.SIGTERM {
				signal.Stop(sigChan)
				// The server should send a runComplete{} to us in response,
				// which we should respond to by terminating the program.
				// In case it doesn't we still want to terminate.
				time.Sleep(200 * time.Millisecond)
				os.Exit(int(128 + syscall.SIGTERM))
			}
		}
	}()

	msg, err := readKnownMsg[runComplete](c.sToC)
	// Make sure we don't tell the server to terminate.
	signal.Stop(sigChan)
	sigChan <- syscall.Signal(0)
	if err == io.EOF {
		serverDead := false
		// Technically this can fail if the OS reuses the PID, but that's a non-issue since it only changes the error message and not behaviour.
		for i := 0; i < 10; i += 1 {
			if !processExists(c.serverPid) {
				serverDead = true
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if serverDead {
			log.Fatalf("Server process %d died unexpectedly", c.serverPid)
		} else {
			log.Fatalf("Recieved EOF from server process %d while waiting for completion", c.serverPid)
		}
	} else if err != nil {
		log.Fatalf("Error while attempting to read message from server: %v", err)
	}
	return msg.ReturnCode
}

// Close closes the connection and associated pipe ends.
func (c *Client) Close() error {
	if c.cToS != nil {
		c.cToS.Close()
	}
	if c.sToC != nil {
		c.sToC.Close()
	}
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}
