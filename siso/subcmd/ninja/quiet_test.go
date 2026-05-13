// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"bytes"
	"io"
	"os"
	"testing"
)

func TestQuietUI_PrintLines(t *testing.T) {
	// Redirect stdout to capture output
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	ui := quietUI{}
	ui.PrintLines("some progress message\n")
	ui.PrintLines("ninja: no work to do.\n\n")
	ui.PrintLines("another message\n")

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)

	got := buf.String()
	want := "ninja: no work to do.\n\n"
	if got != want {
		t.Errorf("quietUI.PrintLines() = %q, want %q", got, want)
	}
}
