// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"fmt"
	"net"
	"syscall"
)

// SendFDs sends a list of file descriptors over a Unix connection.
func SendFDs(conn *net.UnixConn, fds passedFds) error {
	// Must send at least one byte
	data := []byte{0}
	control := syscall.UnixRights(int(fds.Stdin), int(fds.Stdout), int(fds.Stderr), int(fds.CToS), int(fds.SToC))

	nData, nControl, err := conn.WriteMsgUnix(data, control, nil)
	if err != nil {
		return fmt.Errorf("failed to WriteMsgUnix: %w", err)
	}
	if nData != len(data) {
		return fmt.Errorf("unexpected number of data bytes written: got %d, want %d", nData, len(data))
	}
	if nControl != len(control) {
		return fmt.Errorf("unexpected number of control bytes written: got %d, want %d", nControl, len(control))
	}
	return nil
}

// RecvFDs receives a list of file descriptors over a Unix connection.
func RecvFDs(conn *net.UnixConn) (passedFds, error) {
	data := make([]byte, 1)                         // Buffer for the dummy data byte
	control := make([]byte, syscall.CmsgSpace(5*4)) // Space for 5 ints

	_, nControl, _, _, err := conn.ReadMsgUnix(data, control)
	if err != nil {
		return passedFds{}, fmt.Errorf("failed to ReadMsgUnix: %w", err)
	}

	msgs, err := syscall.ParseSocketControlMessage(control[:nControl])
	if err != nil {
		return passedFds{}, fmt.Errorf("failed to parse socket control message: %w", err)
	}

	var fds []int
	for _, msg := range msgs {
		if msg.Header.Level == syscall.SOL_SOCKET && msg.Header.Type == syscall.SCM_RIGHTS {
			receivedFDs, err := syscall.ParseUnixRights(&msg)
			if err != nil {
				return passedFds{}, fmt.Errorf("failed to parse unix rights: %w", err)
			}
			fds = append(fds, receivedFDs...)
		}
	}

	if len(fds) != 5 {
		return passedFds{}, fmt.Errorf("expected to receive 5 FDs, but got %d", len(fds))
	}

	return passedFds{
		Stdin:  uintptr(fds[0]),
		Stdout: uintptr(fds[1]),
		Stderr: uintptr(fds[2]),
		CToS:   uintptr(fds[3]),
		SToC:   uintptr(fds[4]),
	}, nil
}
