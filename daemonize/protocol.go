package daemonize

import (
	"encoding/json"
	"fmt"
	"runtime/debug"
	"syscall"
)

// Handler is the interface for the daemon's core logic.
type Handler interface {
	Run(request []byte) int
	HandleDisconnect()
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
	typeRunRequest messageType = iota
	typeRunStarting
	typeRunComplete
	typeSignalRequest
)

// runRequest is sent by the client to the server to execute a command.
type runRequest struct {
	Version string
	Pid     int
	Request []byte
}

// runStarting is sent by the server to the client when a request is starting.
// It is sent when *any* request is starting, not neccesarily your own.
type runStarting struct {
	VersionMismatch bool
	// PID of the current owner
	Owner           int 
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

func version() (string, error) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", fmt.Errorf("unable to calculate build ID of binary")
	}
	return info.Main.Sum, nil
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
	return &runRequest{
		Version: v,
		Request: bytes,
	}, nil
}

