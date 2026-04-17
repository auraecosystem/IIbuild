// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ui

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestElideMiddle(t *testing.T) {
	for _, tc := range []struct {
		msg   string
		width int
		want  string
	}{
		{
			msg:   "ACTION //third_party/perfetto/protos/perfetto/metrics/webview:descriptor_gen(//build/toolchain/android:android_clang_arm)",
			width: 80,
			want:  "ACTION //third_party/perfetto/protos/p...d/toolchain/android:android_clang_arm)",
		},
		{
			msg:   "pre: 0 local:\033[41m653\033[0m remote:\033[41m12345\033[0m cache: 0.67% fallback: \033[41m873\033[0m",
			width: 80,
			want:  "pre: 0 local:\033[41m653\033[0m remote:\033[41m12345\033[0m cache: 0.67% fallback: \033[41m873\033[0m",
		},
		{
			msg:   "pre: 0 local:\033[41m653\033[0m remote:\033[41m12345\033[0m",
			width: 18,
			want:  "pre: 0 ...e:\033[41m12345\033[0m",
		},
	} {
		got := elideMiddle(tc.msg, tc.width)
		if got != tc.want {
			t.Errorf("elideMiddle(%q, %d)=%q; want %q\nmsg:\n%s\ngot:\n%s", tc.msg, tc.width, got, tc.want, tc.msg, got)
		}
	}
}

// TestTermUIPrintfStripsCursorControlWhenNoColor documents why
// progress.clearFrame cannot route its raw ANSI cursor control bytes
// through ui.Default.Printf. With noColor set, TermUI.msg calls
// StripANSIEscapeCodes, which consumes every CSI sequence including
// \033[K (erase to EOL) and \033[A (cursor up). A clearFrame that
// wrote through Printf would silently lose its cursor movement in
// NO_COLOR builds and the previous frame would stay on screen.
func TestTermUIPrintfStripsCursorControlWhenNoColor(t *testing.T) {
	termUI := &TermUI{noColor: true}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	orig := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = orig })

	// Matches one iteration of progress.clearFrame: carriage
	// return, erase to end of line, move cursor up one row.
	const in = "\r\033[K\033[A"
	termUI.Printf("%s", in)
	if err := w.Close(); err != nil {
		t.Fatalf("w.Close: %v", err)
	}

	var buf strings.Builder
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatalf("io.Copy: %v", err)
	}
	got := buf.String()

	const want = "\r"
	if got != want {
		t.Errorf("TermUI.Printf(noColor=true, %q) wrote %q; want %q (CSI erase-line and cursor-up were stripped)", in, got, want)
	}
}
