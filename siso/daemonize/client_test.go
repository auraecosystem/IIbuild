// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// DummyHandler is a no-op implementation of the Handler interface for testing.
type DummyHandler struct{}

func (ds *DummyHandler) Run(ctx context.Context, b []byte) int  { return 0 }
func (ds *DummyHandler) OnIdle(logger *log.Logger) {}
func (ds *DummyHandler) OnClientInterrupted(cancel context.CancelFunc, logger *log.Logger) {}
func (ds *DummyHandler) OnClientTerminated(logger *log.Logger) {}
func (ds *DummyHandler) OnClientDisconnected(cancel context.CancelFunc, logger *log.Logger) {}

func TestClientServerFlow(t *testing.T) {
	tempDir := t.TempDir()
	socketPath := filepath.Join(tempDir, ".siso_server")

	serverErrChan := make(chan error, 1)
	go func() {
		serverErrChan <- Listen(context.Background(), socketPath, &DummyHandler{}, time.Second)
	}()

	time.Sleep(200 * time.Millisecond)

	updateFunc := func(s string) {
		t.Logf("%s", s)
	}

	client, err := NewClient(socketPath, []byte("test payload"), updateFunc)
	if err != nil {
		t.Fatalf("NewClient(%q) failed: %v", socketPath, err)
	}
	defer client.Close()

	// client.Run() is blocking, so we can't call it directly in this test
	// We mainly tested the connection and initial message exchange in NewClient

	// Optionally, send a signal or other message to test interaction

	time.Sleep(100 * time.Millisecond)
	os.Remove(socketPath)
}
