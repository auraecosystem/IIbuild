// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"syscall"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var defaultBinaryPath string

const idleDuration = 100 * time.Millisecond
const defaultTimeout = 10 * time.Second

func expectMultilineEq(t *testing.T, name string, wantLines []string, got string) {
	gotLines := strings.Split(got, "\n")
	upto := 0
	for idx, want := range wantLines {
		found := false
		for i, gotLine := range gotLines[upto:] {
			if strings.Contains(strings.ToLower(gotLine), strings.ToLower(want)) {
				found = true
				upto += i + 1
				break
			}
		}
		if !found {
			t.Errorf("In %s, unable to find '%s' (index %d):\n%s\n--- STARTING TO LOOK HERE ---\n%s",
				name, want, idx, strings.Join(gotLines[:upto], "\n"), strings.Join(gotLines[upto:], "\n"))
			return // Stop checking further lines if one is missing
		}
	}
}

// Before running the tests, ensure that the example binary is compiled.
func TestMain(m *testing.M) {
	defaultBinaryPath = buildExample("main", "")

	// Run tests
	os.Exit(m.Run())
}


func buildExample(name string, flags string) string {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		panic("Failed to get caller information")
	}
	dir := filepath.Dir(filename)
	out := filepath.Join(dir, name)

	// Build command
	cmd := exec.Command("go", "build", "-o", out, "-gcflags", flags, ".")
	cmd.Dir = filepath.Join(dir, "example")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	err := cmd.Run()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			os.Exit(e.ExitCode())
		}
		panic(fmt.Sprintf("Failed to build example binary: %v", err))
	}

	return out
}

type serverArgs struct {
	t           *testing.T
	tmpDir      string
	name        string
	socketPath  string
	logPath     string
	idleTimeout time.Duration
}

func newServerArgs(t *testing.T, name string, idleTimeout time.Duration) *serverArgs {
	tmp := t.TempDir()
	socketPath := fmt.Sprintf("%s/%s.sock", tmp, name)
	return &serverArgs{
		t:           t,
		tmpDir:      tmp,
		socketPath:  socketPath,
		logPath:     socketPath + ".log",
		name:        name,
		idleTimeout: idleTimeout,
	}
}

func (s *serverArgs) running() (bool, error) {
	content, err := os.ReadFile(s.logPath)
	if err != nil {
		return false, err
	}
	pidMatch := regexp.MustCompile(`Server pid is (\d+)`).FindSubmatch(content)
	if len(pidMatch) == 0 {
		return false, fmt.Errorf("Unable to determine pid of server %s", s.name)
	}
	pid, err := strconv.Atoi(string(pidMatch[1]))
	if err != nil {
		return false, fmt.Errorf("Unable to parse PID string: %v", err)
	}
	// Note: This technically has a race condition where the OS could start another process with the same PID.
	// However, it's quite unlikely, and since this is for a test rather than production code, it's not worth the effort.
	// TODO: if PID is still running, error out
	return processExists(pid), nil
}

func (s *serverArgs) expectServerState(wantLogs []string, wantRunning bool) {
	logContent, err := os.ReadFile(s.logPath)
	if err != nil {
		s.t.Errorf("Failed to read server log file: %v", err)
	} else {
		expectMultilineEq(s.t, fmt.Sprintf("Server logs for %s", s.name), wantLogs, string(logContent))
	}

	running, err := s.running()
	if err != nil {
		s.t.Fatalf("Unable to detect if the server %s was running: %v", s.name, err)
	} else if running && !wantRunning {
		s.t.Fatalf("The server %s was unexpectedly still running", s.name)
	} else if !running && wantRunning {
		s.t.Fatalf("The server %s was unexpectedly shut down", s.name)
	}
}

func (s *serverArgs) expectRunning(wantLogs []string) {
	s.expectServerState(wantLogs, true)
}

func (s *serverArgs) expectShutdown(wantLogs []string) {
	s.expectServerState(wantLogs, false)
}

type clientArgs struct {
	binary string
	name        string
	n           int
	sleep       time.Duration
	sigint      bool
	sigterm     bool
	crash       bool
	wantStdout  []string
	wantStderr  []string
	wantFailure bool
	timeout time.Duration
}

func startClient(s *serverArgs, c *clientArgs) {
	name := fmt.Sprintf("%s/%s", s.name, c.name)
	if c.binary == "" {
		c.binary = defaultBinaryPath
	}
	cmd := exec.Command(c.binary, "-socket", s.socketPath)
	if s.idleTimeout > 0 {
		cmd.Args = append(cmd.Args, "-idle-timeout-ms", fmt.Sprint(s.idleTimeout.Milliseconds()))
	}
	if c.n > 0 {
		cmd.Args = append(cmd.Args, "-n", fmt.Sprint(c.n))
	}
	if c.sleep > 0 {
		cmd.Args = append(cmd.Args, "-sleep", fmt.Sprint(c.sleep.Milliseconds()))
	}
	if c.sigint {
		cmd.Args = append(cmd.Args, "-sigint")
	}
	if c.sigterm {
		cmd.Args = append(cmd.Args, "-sigterm")
	}
	if c.crash {
		cmd.Args = append(cmd.Args, "-crash")
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	println("Running command", strings.Join(cmd.Args, " "))
	if err := cmd.Start(); err != nil {
		s.t.Fatalf("Unable to start client: %v", err)
	}

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- cmd.Wait()
	}()

	timeout := defaultTimeout
	if c.timeout != 0 {
		timeout = c.timeout
	}
	
	var err error
	select {
	case err = <- doneCh:
	case <-time.After(timeout):
		err = context.DeadlineExceeded
	}

	exitErr, ok := err.(*exec.ExitError)
	if err != nil && !ok {
		s.t.Fatalf("Failed to run %s: %v", name, err)
	} else if c.wantFailure && exitErr == nil {
		s.t.Errorf("Expected %s to fail but it succeeded", name)
	} else if !c.wantFailure && exitErr != nil {
		s.t.Errorf("Expected %s to succeed but it failed", name)
	}
	expectMultilineEq(s.t, fmt.Sprintf("%s's stdout", name), c.wantStdout, stdout.String())
	expectMultilineEq(s.t, fmt.Sprintf("%s's stderr", name), c.wantStderr, stderr.String())
	if err == context.DeadlineExceeded {
		cmd.Process.Signal(syscall.SIGKILL)
	}
}

func TestIdleServerShutsDown(t *testing.T) {
	s := newServerArgs(t, "idle", idleDuration)
	startClient(s, &clientArgs{
		name: "first",
		wantStderr: []string{
			"Attempting to start server",
			"Sum is now 1",
		},
	})
	// This should connect to the existing daemon, so the sum should now be 2.
	startClient(s, &clientArgs{
		name:       "second",
		wantStderr: []string{"Sum is now 2"},
	})
	s.expectRunning([]string{"Returning 0 to client", "Returning 0 to client"})
	time.Sleep(s.idleTimeout + 50*time.Millisecond)
	s.expectShutdown([]string{"Marking server as idle"})
}

func TestClientReceivesInterrupt(t *testing.T) {
	s := newServerArgs(t, "interrupt", idleDuration)
	sleepDuration := 5 * time.Second
	start := time.Now()
	startClient(s, &clientArgs{
		name:   "client",
		sigint: true,
		sleep:  sleepDuration,
		// The client will be interrupted, so it should fail
		wantFailure: true,
	})
	if time.Since(start) > sleepDuration {
		t.Error("Interrupt didn't interrupt sleep")
	}
	// The server should still be running after the client control-C's.
	s.expectRunning([]string{
		"Client received control-C",
	})
}

func TestClientReceivesSigterm(t *testing.T) {
	s := newServerArgs(t, "terminated", 200*time.Millisecond)
	sleepDuration := 5 * time.Second
	start := time.Now()
	startClient(s, &clientArgs{
		name:    "client",
		sigterm: true,
		sleep:   sleepDuration,
		// The client will be interrupted, so it should fail
		wantFailure: true,
	})
	if time.Since(start) > sleepDuration {
		t.Error("SIGTERM didn't interrupt sleep")
	}
	// The server should have shut down now.
	time.Sleep(s.idleTimeout / 4)
	s.expectShutdown([]string{
		"Client was terminated",
	})
}

func TestServerCrashes(t *testing.T) {
	s := newServerArgs(t, "crashes", 200*time.Millisecond)
	startClient(s, &clientArgs{
		name:  "client",
		crash: true,
		// The client will be interrupted, so it should fail
		wantFailure: true,
		timeout: 3 * time.Second,
		wantStderr:  []string{
			"panic: Received request to crash server",
			// Verify that the stack trace is showing. It always starts with "goroutine"
			"goroutine",
		},
	})
	// For some reason, the process sticks around even after it crashes.
	time.Sleep(s.idleTimeout / 4)
	s.expectShutdown(nil)
}

func TestRequestsQueued(t *testing.T) {
	s := newServerArgs(t, "queue", 200*time.Millisecond)
	var wg sync.WaitGroup
	parallelism := 5
	sleepDuration := 200 * time.Millisecond
	start := time.Now()
	wg.Add(parallelism)
	for i := 0; i < parallelism; i += 1 {
		go func(i int) {
			if i > 0 {
				// We sleep to ensure that the requests are received at the correct time.
				time.Sleep(time.Duration(i) * (sleepDuration / 3))
				wantServerLogs := make([]string, i)
				for j := 0; j < i; j += 1 {
					wantServerLogs[j] = "Received run request from client"
				}
				s.expectRunning(wantServerLogs)
			}
			startClient(s, &clientArgs{
				name:       fmt.Sprintf("client %d", i+1),
				sleep:      sleepDuration,
				wantStderr: []string{fmt.Sprintf("Sum is now %d", i+1)},
			})
			wg.Done()
		}(i)
	}
	wg.Wait()
	if time.Since(start) < sleepDuration*time.Duration(parallelism) {
		t.Errorf("Clients are not being executed sequentially")
	}
}

func TestDifferentBuildIds(t *testing.T) {
	// Build with a different set of flags to ensure a different build ID.
	path := buildExample("main-unopt", "-N")
	s := newServerArgs(t, "buildid", 200 * time.Millisecond)
	startClient(s, &clientArgs{wantStderr: []string{"Sum is now 1"}})
	startClient(s, &clientArgs{wantStderr: []string{"Sum is now 2"}})
	startClient(s, &clientArgs{
		binary: path,
		wantStderr: []string{"Sum is now 1"},
	})
}
