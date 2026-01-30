// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const readyMsg = "Daemon server ready"

// TODO: delete
// func fdExists(fd int) bool {
// 	// F_GETFD gets the file descriptor flags (like close-on-exec)
// 	_, err := syscall.FcntlInt(uintptr(fd), syscall.F_GETFD, 0)
// 	if err != nil {
// 		if errors.Is(err, syscall.EBADF) {
// 			return false // Descriptor is definitely not open
// 		}
// 	}
// 	return true // Descriptor exists
// }
type instance struct {
	value  *runStarting
	update chan *runStarting
}

type server struct {
	version string
	handler Handler
	queue   []*instance
	mutex   sync.Mutex
	Close   func()
	logger  *log.Logger
	idleCh  chan bool
	stdin   int
	stdout  int
	stderr  int
}

func (s *server) finished(r *runStarting) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	isExecuting := len(s.queue) > 0 && s.queue[0].value == r
	s.queue = slices.DeleteFunc(s.queue, func(i *instance) bool { return i.value == r })

	if isExecuting && len(s.queue) > 0 {
		newHead := s.queue[0].value
		for _, i := range s.queue {
			select {
			case i.update <- newHead:
			default:
			}
		}
	}

	if len(s.queue) == 0 {
		s.idleCh <- true
	}
}

func (s *server) enqueue(r *runStarting) <-chan *runStarting {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.idleCh <- false

	ch := make(chan *runStarting, 1)
	inst := &instance{value: r, update: ch}
	s.queue = append(s.queue, inst)

	if len(s.queue) == 1 {
		ch <- r
	} else {
		ch <- s.queue[0].value
	}
	return ch
}

type flushingWriter struct {
	w *os.File
}

func (fw *flushingWriter) Write(p []byte) (n int, err error) {
	n, err = fw.w.Write(p)
	if err != nil {
		return n, err
	}
	err = fw.w.Sync() // Sync flushes the file's in-memory data to disk
	return n, err
}

// Listen starts a Unix Domain Socket listener at the given socket path.
func Listen(ctx context.Context, socketPath string, handler Handler, idleTimeout time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	logFile, err := os.OpenFile(socketPath+".log", os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open server log file: %w", err)
	}
	// Not closing logFile, since we want it open until process exits.
	logger := log.New(&flushingWriter{w: logFile}, "", log.LstdFlags|log.Lshortfile)
	logger.Printf("Server pid is %d\n", os.Getpid())

	v, err := version()
	if err != nil {
		err = fmt.Errorf("Failed to get version: %v", err)
		logger.Println(err)
		return err
	}
	logger.Printf("Server version is %s\n", v)
	stdin, err := syscall.Dup(int(os.Stdin.Fd()))
	if err != nil {
		logger.Fatalf("error Dup stdin: %v\n", err)
	}
	stdout, err := syscall.Dup(int(os.Stdout.Fd()))
	if err != nil {
		logger.Fatalf("error Dup stdout: %v\n", err)
	}
	stderr, err := syscall.Dup(int(os.Stderr.Fd()))
	if err != nil {
		logger.Fatalf("error Dup stderr: %v\n", err)
	}

	s := &server{
		version: v,
		handler: handler,
		logger:  logger,
		idleCh:  make(chan bool),
		stdin:   stdin,
		stdout:  stdout,
		stderr:  stderr,
	}

	go func() {
		idling := true
		for {
			select {
			case idling = <-s.idleCh:
			case <-time.After(idleTimeout):
				if idling {
					s.logger.Println("Marking server as idle")
					s.handler.OnIdle(s.logger)
					cancel()
				}
			}
		}
	}()

	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		err = fmt.Errorf("failed to remove stale socket: %w", err)
		logger.Println(err)
		return err
	}

	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		err = fmt.Errorf("failed to listen on unix socket: %w", err)
		logger.Println(err)
		return err
	}

	go func() {
		<-ctx.Done()
		logger.Println("Stopping listening for connections")
		listener.Close()
	}()

	s.Close = func() {
		logger.Println("Cleaning up server socket")
		os.Remove(socketPath)
		logFile.Close()
	}
	defer s.Close()

	logger.Printf("Server listening on %s\n", socketPath)
	fmt.Println(readyMsg)
	for {
		conn, err := listener.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return nil
			default:
				s.logger.Printf("Error accepting connection: %v\n", err)
			}
		} else {
			go handleConnection(ctx, s, conn.(*net.UnixConn) )
		}
	}
}

func envMap(env []string) map[string]string {
	out := make(map[string]string)
	for _, kv := range env {
		idx := strings.IndexByte(kv, '=')
		out[kv[:idx]] = kv[idx + 1:]
	}
	return out
}

// handleConnection manages a single client connection.
func handleConnection(ctx context.Context, s *server, conn *net.UnixConn) {
	ctx, cancel := context.WithCancel(ctx)
	defer conn.Close()
	s.logger.Printf("Accepted connection")

	fds, err := RecvFDs(conn)
	if err != nil {
		s.logger.Printf("Error receiving FDs: %v\n", err)
		return
	}

	defer syscall.Close(int(fds.CToS))
	defer syscall.Close(int(fds.SToC))
	// Do not defer this (unless we come up with a mechanism to only run it once).
	// Otherwise this can run twice, which is disastrous when it reuses file descriptors.
	closeStdio := func() {
		syscall.Close(int(fds.Stdin))
		syscall.Close(int(fds.Stdout))
		syscall.Close(int(fds.Stderr))
	}

	cToS := os.NewFile(fds.CToS, "cToS")
	defer cToS.Close()
	sToC := os.NewFile(fds.SToC, "sToC")
	defer sToC.Close()

	msg, err := readKnownMsg[runRequest](cToS)
	if err != nil {
		s.logger.Printf("Failed to read runRequest: %v\n", err)
		closeStdio()
		return
	}
	s.logger.Printf("Received run request from client %d\n", msg.Pid)

	ready := &runStarting{
		ServerPid: os.Getpid(),
		VersionMismatch: s.version != msg.Version,
		Owner:           msg.Pid,
	}

	updateChan := s.enqueue(ready)

	var currentRun *runStarting
	for {
		currentRun = <-updateChan
		if err := WriteMsg(sToC, currentRun); err != nil {
			s.logger.Printf("Failed to write initial runStarting: %v\n", err)
			cancel()
			closeStdio()
			s.finished(ready)
			return
		}

		if currentRun.Owner == msg.Pid {
			s.logger.Printf("Client %d now owns the server\n", msg.Pid)
			if currentRun.VersionMismatch {
				// We notify all users in the queue, but only care if it gets delivered to this specific one.
				_, _ = readKnownMsg[ack](cToS)
				s.logger.Printf("Version mismatch for client %d, server killing itself", msg.Pid)
				cancel()
				closeStdio()
				s.Close()
				return
			}
			break
		}
	}

	// Stdio redirection
	if err := syscall.Dup2(int(fds.Stderr), syscall.Stderr); err != nil {
		s.logger.Printf("error Dup2 stderr %d: %v\n", fds.Stderr, err)
	}

	// We now have a stderr that we can write to.
	printError := func(format string, args ...any) {
		s.logger.Printf(format, args...)
		println(fmt.Sprintf(format, args...))
	}
	if err := syscall.Dup2(int(fds.Stdin), syscall.Stdin); err != nil {
		s.logger.Printf("error Dup2 stdin %d: %v", fds.Stdin, err)
	}
	if err := syscall.Dup2(int(fds.Stdout), syscall.Stdout); err != nil {
		printError("error Dup2 stdout %d: %v", fds.Stdout, err)
	}
	closeStdio()

	done := false
	go func() {
		for {
			sigMsg, err := readKnownMsg[signalRequest](cToS)
			// When this finishes, the client will disconnect and we'll
			// probably receive a EOF.
			if done {
				return
			}
			if err != nil {
				if err == io.EOF {
					s.logger.Println("Client disconnected")
					s.handler.OnClientDisconnected(cancel, s.logger)
				} else {
					printError("Failed to read signalRequest: %v", err)
				}
				s.finished(ready)
				return
			}
			s.logger.Printf("Server received signal: %v", sigMsg.Signal)
			switch sigMsg.Signal {
			case syscall.SIGINT:
				s.logger.Printf("Client received control-C\n")
				s.handler.OnClientInterrupted(cancel, s.logger)
			case syscall.SIGTERM:
				cancel()
				_ = WriteMsg(sToC, &runComplete{ReturnCode: int(128 + syscall.SIGTERM)})
				s.logger.Printf("Client was terminated\n")
				s.handler.OnClientTerminated(s.logger)
				return
			default:
				s.logger.Printf("Unsupported signal %d", sigMsg.Signal)
			}
		}
	}()

	oldEnv := envMap(os.Environ())
	newEnv := envMap(msg.Env)
	for k, v := range newEnv {
		os.Setenv(k, v)
	}
	for k, _ := range oldEnv {
		if _, ok := newEnv[k]; !ok && k != "DAEMONIZE" {
			os.Unsetenv(k)
		}
	}
	if err := os.Chdir(msg.WorkDir); err != nil {
		printError("Failed to cd into %s: %v", msg.WorkDir, err)
		s.finished(ready)
		return
	}
	os.Args = msg.Args
	returnCode := s.handler.Run(ctx, msg.Request)
	s.logger.Printf("Returning %d to client %d", returnCode, msg.Pid)
	// Restore the original FDs, otherwise when the client finishes, the file
	// descriptors will stick around.
	if err := syscall.Dup2(s.stdin, int(os.Stdin.Fd())); err != nil {
		s.logger.Fatalf("Failed to restore stdin: %v", err)
	}
	if err := syscall.Dup2(s.stdout, int(os.Stdout.Fd())); err != nil {
		s.logger.Fatalf("Failed to restore stdout: %v", err)
	}
	if err := syscall.Dup2(s.stderr, int(os.Stderr.Fd())); err != nil {
		s.logger.Fatalf("Failed to restore stderr: %v", err)
	}
	done = true

	if err := WriteMsg(sToC, &runComplete{
		ReturnCode: returnCode,
	}); err != nil {
		s.logger.Printf("Failed to write runComplete: %v\n", err)
	}
	s.finished(ready)
}
