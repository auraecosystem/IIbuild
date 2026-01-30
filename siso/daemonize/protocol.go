// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"syscall"
)

// Handler is the interface for the daemon's core logic.
type Handler interface {
	// Run runs a single request from a client.
	// request is json-encoded.
	Run(ctx context.Context, request []byte) int

	// OnIdle is called before the server starts shutting down.
	// This is in case you need to do anything to gracefully shut down.
	OnIdle(logger *log.Logger)

	// OnClientInterrupt is called when the client recieves SIGINT (control-C).
	// Cancel cancels the request for that client.
	OnClientInterrupted(cancel context.CancelFunc, logger *log.Logger)
	// OnClientTerminated is called when the client recieves SIGTERM
	OnClientTerminated(logger *log.Logger)
	// OnClientDisconnected is called when the client disconnects.
	// Cancel cancels the request for that client.
	OnClientDisconnected(cancel context.CancelFunc, logger *log.Logger)
}

// File descriptors to be sent with the initial request.
type passedFds struct {
	Stdin  uintptr
	Stdout uintptr
	Stderr uintptr
	CToS   uintptr
	SToC   uintptr
}

// MessageType is an enum for different message types.
type messageType uint32

const (
	// Do not change the order of these.
	// Treat them the same as protos in that there are reserved message types
	// if message types are deprecated.
	typeRunRequest messageType = iota
	typeRunStarting
	typeRunComplete
	typeSignalRequest
	typeAck
)

// runRequest is sent by the client to the server to execute a command.
type runRequest struct {
	// The cwd of the client process
	WorkDir string
	// The environment variables of the client pprocess
	Env []string
	// The os.Args of the client process
	Args []string
	// The version of the client binary
	Version string
	Pid     int
	Request []byte
}
type ack struct{}

// runStarting is sent by the server to the client when a request is starting.
// It is sent when *any* request is starting, not neccesarily your own.
type runStarting struct {
	VersionMismatch bool
	ServerPid int
	// PID of the current owner
	Owner int
}

// runComplete is sent by the server when a request finishes.
type runComplete struct {
	ReturnCode int
}

// signalRequest is sent by the client to tell the server that it received a
// signal.
type signalRequest struct {
	Signal syscall.Signal
}

func newRunRequest(request any) (*runRequest, error) {
	bytes, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	v, err := version()
	if err != nil {
		return nil, err
	}
	d, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return &runRequest{
		WorkDir: d,
		Env: os.Environ(),
		Args: os.Args,
		Version: v,
		Request: bytes,
	}, nil
}
