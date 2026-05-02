// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ui

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
)

// ansiStripWriter wraps an io.Writer and strips CSI escape sequences from
// each Write before forwarding the rest. The fast path is a single
// IndexByte lookup; the slow path only triggers when an actual escape
// byte is in the buffer.
//
// fmt.Fprintf flushes its internal pp buffer in a single Write call, so a
// single Write boundary is enough to recognize complete escape sequences
// without holding state across calls.
type ansiStripWriter struct {
	w io.Writer
}

func (a *ansiStripWriter) Write(p []byte) (int, error) {
	if bytes.IndexByte(p, '\033') < 0 {
		_, err := a.w.Write(p)
		if err != nil {
			return 0, err
		}
		return len(p), nil
	}
	stripped := make([]byte, 0, len(p))
	for i := 0; i < len(p); {
		if p[i] != '\033' {
			j := bytes.IndexByte(p[i:], '\033')
			if j < 0 {
				stripped = append(stripped, p[i:]...)
				break
			}
			stripped = append(stripped, p[i:i+j]...)
			i += j
		}
		if i+1 >= len(p) {
			break
		}
		if p[i+1] != '[' {
			i++
			continue
		}
		i += 2
		for i < len(p) && !unicode.IsLetter(rune(p[i])) {
			i++
		}
		if i < len(p) {
			i++
		}
	}
	_, err := a.w.Write(stripped)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

var (
	ansiStripStdout io.Writer = &ansiStripWriter{w: os.Stdout}
	ansiStripStderr io.Writer = &ansiStripWriter{w: os.Stderr}
)

type logSpinner struct {
	started time.Time
}

// Start implements the ui.spinner interface.
// Because a log-based UI cannot support an animated spinner, this is used only to report spinner completion.
func (l *logSpinner) Start(format string, args ...any) {
	l.started = time.Now()
	fmt.Printf(format, args...)
}

// Stop implements the ui.spinner interface.
// Because a log-based UI cannot support an animated spinner, this is used to report how long the spinner operation took to complete.
func (l *logSpinner) Stop(err error) {
	if err != nil {
		fmt.Printf(" failed %s %v\n", time.Since(l.started), err)
		return
	}
	fmt.Printf(" done %s\n", time.Since(l.started))
}

// Done finishes the spinner with message.
func (l *logSpinner) Done(format string, args ...any) {
	fmt.Printf(" %s %s\n", fmt.Sprintf(format, args...), time.Since(l.started))
}

// LogUI is a log-based UI.
type LogUI struct{}

// PrintLines implements the ui.ui interface.
// Because a log-based UI cannot support erasing previous lines, msgs will be printed as-is.
func (LogUI) PrintLines(msgs ...string) {
	for i := range msgs {
		msgs[i] = StripANSIEscapeCodes(msgs[i])
	}
	io.WriteString(os.Stdout, strings.Join(msgs, "\t")+"\n")
}

// NewSpinner returns an implementation of ui.spinner.
func (LogUI) NewSpinner() Spinner {
	return &logSpinner{}
}

// Printf prints to stdout, stripping ansi escape sequences. The format
// is rendered directly into a stripping writer so we do not allocate the
// intermediate Sprintf string.
func (LogUI) Printf(format string, args ...any) {
	fmt.Fprintf(ansiStripStdout, format, args...)
}

// Infof reports to stderr, stripping ansi escape sequences.
func (LogUI) Infof(format string, args ...any) {
	fmt.Fprintf(ansiStripStderr, format, args...)
}

// Warningf reports to stderr, stripping ansi escape sequences.
func (LogUI) Warningf(format string, args ...any) {
	fmt.Fprintf(ansiStripStderr, format, args...)
}

// Errorf reports to stderr, stripping ansi escape sequences.
func (LogUI) Errorf(format string, args ...any) {
	fmt.Fprintf(ansiStripStderr, format, args...)
}
