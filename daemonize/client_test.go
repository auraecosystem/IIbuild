package daemonize

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// DummyHandler is a no-op implementation of the Handler interface for testing.
type DummyHandler struct{}

func (ds *DummyHandler) Run(b []byte) int            { return 0 }
func (ds *DummyHandler) HandleDisconnect()             {}

func TestClientServerFlow(t *testing.T) {
	tempDir := t.TempDir()
	socketPath := filepath.Join(tempDir, ".siso_server")

	serverErrChan := make(chan error, 1)
	go func() {
		serverErrChan <- Listen(socketPath, &DummyHandler{})
	}()

	time.Sleep(200 * time.Millisecond)

	updateFunc := func(format string, args ...any) {
		t.Logf(format, args...)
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
