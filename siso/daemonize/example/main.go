// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"syscall"
	"time"

	"go.chromium.org/build/siso/daemonize"
)

type Request struct {
	N       int
	SleepMS int
	Crash   bool
	Error   string
	Stdout  string
	Stderr  string
}

type SimpleHandler struct {
	cancel func()
	sum    int
}

// Global variables for flags
var (
	idleTimeoutMs int
	socketPath    string
	request       Request
	sigint        bool
	sigterm       bool
)

func parseFlags() {
	flag.StringVar(&socketPath, "socket", "", "Socket path to use")
	flag.IntVar(&idleTimeoutMs, "idle-timeout-ms", 300*1000, "Milliseconds to wait for in handler")

	flag.IntVar(&request.N, "n", 1, "Number to add")
	flag.IntVar(&request.SleepMS, "sleep", 0, "Milliseconds to sleep in handler")
	flag.BoolVar(&request.Crash, "crash", false, "Request server to crash itself")
	flag.StringVar(&request.Error, "error", "", "Error message for the handler to return")
	flag.StringVar(&request.Stdout, "stdout", "", "Message to print to stdout from handler")
	flag.StringVar(&request.Stderr, "stderr", "", "Message to print to stderr from handler")

	flag.BoolVar(&sigint, "sigint", false, "Simulate a Control-C in the client")
	flag.BoolVar(&sigterm, "sigterm", false, "Simulate a user killing the client")

	flag.Parse()
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (h *SimpleHandler) Main(ctx context.Context, r *Request) error {
	fmt.Printf("Request received: %+v\n", r)
	if r.Stdout != "" {
		fmt.Println(r.Stdout)
	}
	if r.Stderr != "" {
		fmt.Fprintln(os.Stderr, r.Stderr)
	}
	if r.SleepMS > 0 {
		log.Printf("Sleeping for %dms", r.SleepMS)
		if err := sleep(ctx, time.Duration(r.SleepMS) * time.Millisecond); err != nil {
			return err
		}
		log.Println("Sleep complete")
	}
	if r.Error != "" {
		return fmt.Errorf("%s", r.Error)
	}
	if r.Crash {
		panic("Received request to crash server")
	}
	h.sum += r.N
	log.Printf("Sum is now %d\n", h.sum)
	return nil
}

func (h *SimpleHandler) Run(ctx context.Context, request []byte) int {
	r := Request{}
	if err := json.Unmarshal(request, &r); err != nil {
		log.Printf("Error unmarshaling request: %v", err)
		return 1
	}
	if err := h.Main(ctx, &r); err != nil {
		log.Printf("Error in Main: %v", err)
		return 1
	}
	return 0
}

func (h *SimpleHandler) OnIdle(logger *log.Logger) {
	println("graceful cleanup goes here")
}
func (h *SimpleHandler) OnClientDisconnected(cancel context.CancelFunc, logger *log.Logger) {
}

func (h *SimpleHandler) OnClientInterrupted(cancel context.CancelFunc, logger *log.Logger) {
	println("Client received SIGINT. Cancelling the current request")
	cancel()
}

func (h *SimpleHandler) OnClientTerminated(logger *log.Logger) {
	println("Client received SIGTERM. Killing the server too")
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
}

func main() {
	parseFlags()

	if socketPath == "" {
		log.Fatal("-socket is required")
	}

	if (sigint || sigterm) && request.SleepMS == 0 {
		// Ensure that the server hasn't completed the request by the time it
		// receives the message from the client.
		request.SleepMS = 5000
	}

	updateFunc := func(msg string) {
		log.Printf("[CLIENT] %s", msg)
	}

	err := daemonize.NewDaemon(context.Background(), socketPath, &SimpleHandler{}, &request, updateFunc, func() {
		if sigint {
			go syscall.Kill(os.Getpid(), syscall.SIGINT)
		}
		if sigterm {
			go syscall.Kill(os.Getpid(), syscall.SIGTERM)
		}
	}, time.Duration(idleTimeoutMs) * time.Millisecond)
	if err != nil {
		log.Fatalf("NewDaemon failed: %v", err)
	}
}
