// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func startServer(socketPath string) (chan struct{}, error) {
	// Windows doesn't support fork(), so this is how we do it in a cross-platform way.
	log.Println("Attempting to start server...")
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("failed to get executable path: %w", err)
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
	cmd.Env = append(cmd.Env, fmt.Sprintf("DAEMONIZE=%s", socketPath))
	ch := make(chan struct{})

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to start server process: %w", err)
	}
	go func() {
		stdout := bufio.NewScanner(stdoutPipe)
		for stdout.Scan() {
			text := stdout.Text()
			if text == readyMsg {
				ch <- struct{}{}
				return
			}
			fmt.Println("Server stdout: > ", stdout.Text())
		}
	}()

	// In the event that the server crashes on the first request, it becomes a
	// zombie process unless the parent process waits on it.
	go cmd.Wait()

	return ch, nil
}

func NewDaemon(ctx context.Context, socketPath string, handler Handler, request any, update func(string), ready func(), idleTimeout time.Duration) error {
	daemon := os.Getenv("DAEMONIZE")
	if daemon != "" {
		return Listen(ctx, daemon, handler, idleTimeout)
	} else {
		client, err := NewClient(socketPath, request, update)
		if err != nil {
			return err
		}
		ready()
		returnCode := client.Run()
		os.Exit(returnCode)
	}
	return nil
}
