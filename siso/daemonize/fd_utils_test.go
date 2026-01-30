// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"net"
	"os"
	"syscall"
	"testing"
)

func TestSendRecvFDs(t *testing.T) {
	// Create a Unix socket pair for communication
	sockPair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("Failed to create socket pair: %v", err)
	}
	defer syscall.Close(sockPair[0])
	defer syscall.Close(sockPair[1])

	c1 := os.NewFile(uintptr(sockPair[0]), "client")
	s1 := os.NewFile(uintptr(sockPair[1]), "server")
	defer c1.Close()
	defer s1.Close()

	clientConn, err := net.FileConn(c1)
	if err != nil {
		t.Fatalf("Failed to create client connection: %v", err)
	}
	defer clientConn.Close()

	serverConn, err := net.FileConn(s1)
	if err != nil {
		t.Fatalf("Failed to create server connection: %v", err)
	}
	defer serverConn.Close()

	unixClientConn := clientConn.(*net.UnixConn)
	unixServerConn := serverConn.(*net.UnixConn)

	// Create pipes for the test
	cToSRead, cToSWrite, _ := os.Pipe()
	defer cToSRead.Close()
	defer cToSWrite.Close()
	sToCRead, sToCWrite, _ := os.Pipe()
	defer sToCRead.Close()
	defer sToCWrite.Close()

	sentFds := passedFds{
		Stdin:  uintptr(os.Stdin.Fd()),
		Stdout: uintptr(os.Stdout.Fd()),
		Stderr: uintptr(os.Stderr.Fd()),
		CToS:   uintptr(cToSRead.Fd()),
		SToC:   uintptr(sToCWrite.Fd()),
	}

	go func() {
		if err := SendFDs(unixClientConn, sentFds); err != nil {
			t.Errorf("SendFDs failed: %v", err)
		}
	}()

	receivedFds, err := RecvFDs(unixServerConn)
	if err != nil {
		t.Fatalf("RecvFDs failed: %v", err)
	}

	if receivedFds.Stdin == sentFds.Stdin || receivedFds.Stdout == sentFds.Stdout || receivedFds.Stderr == sentFds.Stderr || receivedFds.CToS == sentFds.CToS || receivedFds.SToC == sentFds.SToC {
		t.Errorf("Received FDs should be different from sent FDs")
	}

	// Close received FDs
	syscall.Close(int(receivedFds.Stdin))
	syscall.Close(int(receivedFds.Stdout))
	syscall.Close(int(receivedFds.Stderr))
	syscall.Close(int(receivedFds.CToS))
	syscall.Close(int(receivedFds.SToC))
}
