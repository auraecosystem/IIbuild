// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/execute"
	epb "go.chromium.org/build/siso/execute/proto"
)

// startTestServer starts an in-process localexec server on a unique unix
// socket and returns a connected client. It does not spawn a child process,
// so it works under `go test` (unlike StartServer).
func startTestServer(t *testing.T) *Client {
	t.Helper()
	ctx := t.Context()
	// Keep the socket path well under the ~104 byte sun_path limit; t.TempDir()
	// on macOS (/var/folders/...) can be too long.
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("siso_le_test_%d.sock", os.Getpid()))
	t.Cleanup(func() { os.Remove(sock) })
	addr := "unix:" + sock

	srv, err := NewServer(ctx, addr)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	go srv.Run()
	t.Cleanup(srv.Stop)

	client, err := NewClient(ctx, addr)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestServerExecute(t *testing.T) {
	ctx := t.Context()
	client := startTestServer(t)

	cmd := &execute.Cmd{
		ID:   "test-ok",
		Args: []string{"/bin/sh", "-c", "echo out; echo err >&2"},
		Env:  os.Environ(),
	}
	res, err := client.Execute(ctx, cmd)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got, want := res.ExitCode, int32(0); got != want {
		t.Errorf("ExitCode = %d; want %d", got, want)
	}
	if got, want := string(res.StdoutRaw), "out\n"; got != want {
		t.Errorf("StdoutRaw = %q; want %q", got, want)
	}
	if got, want := string(res.StderrRaw), "err\n"; got != want {
		t.Errorf("StderrRaw = %q; want %q", got, want)
	}
	// stdout/stderr must also be mirrored into the cmd's buffers so callers
	// reading cmd.Stdout()/Stderr() (gccutil/msvcutil) still work.
	if got, want := string(cmd.Stdout()), "out\n"; got != want {
		t.Errorf("cmd.Stdout() = %q; want %q", got, want)
	}
	if got, want := string(cmd.Stderr()), "err\n"; got != want {
		t.Errorf("cmd.Stderr() = %q; want %q", got, want)
	}

	// The rusage must survive the marshal/round-trip through the server,
	// nested in AuxiliaryMetadata as epb.Rusage (read by build/metrics.go).
	var found bool
	for _, any := range res.ExecutionMetadata.GetAuxiliaryMetadata() {
		ru := &epb.Rusage{}
		if any.UnmarshalTo(ru) == nil {
			found = true
			// Utime+Stime should be non-negative durations; presence is the
			// important property (exact values are nondeterministic).
			if ru.Utime == nil || ru.Stime == nil {
				t.Errorf("rusage missing utime/stime: %+v", ru)
			}
		}
	}
	if !found {
		t.Errorf("no epb.Rusage in AuxiliaryMetadata; metrics round-trip broken")
	}
}

func TestServerExecuteExitCode(t *testing.T) {
	ctx := t.Context()
	client := startTestServer(t)

	cmd := &execute.Cmd{
		ID:   "test-exit",
		Args: []string{"/bin/sh", "-c", "exit 3"},
		Env:  os.Environ(),
	}
	res, err := client.Execute(ctx, cmd)
	if err != nil {
		// A non-zero exit is conveyed via ExitCode, not a transport error.
		t.Fatalf("Execute: %v", err)
	}
	if got, want := res.ExitCode, int32(3); got != want {
		t.Errorf("ExitCode = %d; want %d", got, want)
	}
}

func TestServerExecuteNoArgs(t *testing.T) {
	ctx := t.Context()
	client := startTestServer(t)

	cmd := &execute.Cmd{ID: "test-empty"}
	_, err := client.Execute(ctx, cmd)
	if err == nil {
		t.Fatalf("Execute with no args: got nil error; want InvalidArgument")
	}
}
