// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"go.chromium.org/build/siso/build"
)

func TestQuietUI_StatusUpdates(t *testing.T) {
	status := &quietStatus{}
	ui := quietUI{
		status: status,
	}

	ui.PlanHasTotalSteps(50)
	if status.total != 50 {
		t.Errorf("total = %d; want 50", status.total)
	}

	// Create a dummy step.
	step := build.NewStepForTest(1, nil)

	// Redirect stdout/stderr to devnull to ensure no panic if they are written to.
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()

	oldStdout := os.Stdout
	oldStderr := os.Stderr
	os.Stdout = devNull
	os.Stderr = devNull
	defer func() {
		os.Stdout = oldStdout
		os.Stderr = oldStderr
	}()

	// This should not panic and should increment done.
	ui.BuildActionFinished(step)

	if status.done != 1 {
		t.Errorf("done = %d; want 1", status.done)
	}

	ui.BuildActionCanceled(step)
	if status.done != 2 {
		t.Errorf("done = %d; want 2", status.done)
	}
}

func TestQuietSpinner_Heartbeat(t *testing.T) {
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = oldStdout
	}()

	status := &quietStatus{
		total: 100,
		done:  42,
	}
	spinner := &quietSpinner{
		heartbeatPeriod: 5 * time.Millisecond,
		status:          status,
	}

	spinner.Start("")
	// Read 1 byte to ensure the ticker has fired.
	var b [1]byte
	_, err = r.Read(b[:])
	if err != nil {
		t.Fatalf("failed to read from pipe: %v", err)
	}
	spinner.Stop(nil)

	w.Close()
	var buf bytes.Buffer
	buf.Write(b[:])
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatal(err)
	}
	r.Close()
	output := buf.String()

	if !strings.Contains(output, "[42/100]") {
		t.Errorf("expected heartbeat to print '[42/100]', got: %q", output)
	}
}

func TestQuietSpinner_HeartbeatFallback(t *testing.T) {
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = oldStdout
	}()

	// No status or total is 0.
	spinner := &quietSpinner{
		heartbeatPeriod: 5 * time.Millisecond,
	}

	spinner.Start("")
	// Read 1 byte to ensure the ticker has fired.
	var b [1]byte
	_, err = r.Read(b[:])
	if err != nil {
		t.Fatalf("failed to read from pipe: %v", err)
	}
	spinner.Stop(nil)

	w.Close()
	var buf bytes.Buffer
	buf.Write(b[:])
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatal(err)
	}
	r.Close()
	output := buf.String()

	if !strings.Contains(output, ".") {
		t.Errorf("expected fallback heartbeat to print '.', got: %q", output)
	}
}
