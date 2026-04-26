// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package log

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// stripANSI removes ANSI color escape sequences so substring assertions stay
// readable. It is intentionally simple — fine for the well-formed output the
// handler produces.
func stripANSI(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && s[j] != 'm' {
				j++
			}
			if j < len(s) {
				i = j + 1
				continue
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func handle(t *testing.T, h *PrettyHandler, level slog.Level, msg string, attrs ...slog.Attr) {
	t.Helper()
	r := slog.NewRecord(time.Time{}, level, msg, 0)
	r.AddAttrs(attrs...)
	if err := h.Handle(context.Background(), r); err != nil {
		t.Fatalf("Handle: %v", err)
	}
}

func TestPrettyHandler_Enabled_RespectsLevel(t *testing.T) {
	infoH := NewPrettyHandler(&bytes.Buffer{}, nil) // default = LevelInfo
	if infoH.Enabled(context.Background(), slog.LevelDebug) {
		t.Errorf("default handler enabled at Debug")
	}
	if !infoH.Enabled(context.Background(), slog.LevelInfo) {
		t.Errorf("default handler not enabled at Info")
	}

	debugH := NewPrettyHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug})
	if !debugH.Enabled(context.Background(), slog.LevelDebug) {
		t.Errorf("debug-min handler not enabled at Debug")
	}

	errH := NewPrettyHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelError})
	if errH.Enabled(context.Background(), slog.LevelWarn) {
		t.Errorf("error-min handler enabled at Warn")
	}
	if !errH.Enabled(context.Background(), slog.LevelError) {
		t.Errorf("error-min handler not enabled at Error")
	}
}

func TestPrettyHandler_FormatLevels(t *testing.T) {
	tests := []struct {
		level slog.Level
		token string
		color string
	}{
		{slog.LevelDebug, "DBG", white},
		{slog.LevelInfo, "INF", green},
		{slog.LevelWarn, "WRN", yellow},
		{slog.LevelError, "ERR", red},
	}
	for _, tc := range tests {
		t.Run(tc.token, func(t *testing.T) {
			var buf bytes.Buffer
			h := NewPrettyHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
			handle(t, h, tc.level, "hi")
			out := buf.String()
			if !strings.Contains(out, tc.color+tc.token) {
				t.Errorf("output %q does not contain %q in %q color", out, tc.token, tc.color)
			}
			// Sanity: stripped output contains the token and message.
			plain := stripANSI(out)
			if !strings.Contains(plain, tc.token) || !strings.Contains(plain, "hi") {
				t.Errorf("stripped output %q missing token %q or message", plain, tc.token)
			}
			if !strings.HasSuffix(out, "\n") {
				t.Errorf("output %q does not end with newline", out)
			}
		})
	}
}

func TestPrettyHandler_AttrsFormatted(t *testing.T) {
	var buf bytes.Buffer
	h := NewPrettyHandler(&buf, nil)
	handle(t, h, slog.LevelInfo, "ready", slog.String("listen", ":8080"), slog.Int("pid", 37556))
	plain := stripANSI(buf.String())
	if !strings.Contains(plain, "listen=:8080") {
		t.Errorf("plain output %q missing listen=:8080", plain)
	}
	if !strings.Contains(plain, "pid=37556") {
		t.Errorf("plain output %q missing pid=37556", plain)
	}
}

// TestPrettyHandler_ErrorAttrColored verifies the special-case color for an
// `error` attribute key — values of attrs named "error" render in red so a
// reader notices.
func TestPrettyHandler_ErrorAttrColored(t *testing.T) {
	var buf bytes.Buffer
	h := NewPrettyHandler(&buf, nil)
	handle(t, h, slog.LevelInfo, "boom", slog.String("error", "kaboom"))
	out := buf.String()
	// printAttr renders as: " <cyan>error<reset>=<red>kaboom<reset>"
	if !strings.Contains(out, "=\x1b[31mkaboom\x1b[0m") {
		t.Errorf("expected red value for error attr, got %q", out)
	}
}

// TestPrettyHandler_WithAttrs_StickAcrossRecords verifies that attributes
// added via WithAttrs are included in every subsequent Handle call without
// having to be re-supplied each time.
func TestPrettyHandler_WithAttrs_StickAcrossRecords(t *testing.T) {
	var buf bytes.Buffer
	base := NewPrettyHandler(&buf, nil)
	withAttrs := base.WithAttrs([]slog.Attr{slog.String("svc", "kajiya")})

	// Two records on the derived handler — both should carry svc=kajiya.
	r1 := slog.NewRecord(time.Time{}, slog.LevelInfo, "first", 0)
	if err := withAttrs.Handle(context.Background(), r1); err != nil {
		t.Fatalf("Handle r1: %v", err)
	}
	r2 := slog.NewRecord(time.Time{}, slog.LevelInfo, "second", 0)
	if err := withAttrs.Handle(context.Background(), r2); err != nil {
		t.Fatalf("Handle r2: %v", err)
	}

	plain := stripANSI(buf.String())
	if got := strings.Count(plain, "svc=kajiya"); got != 2 {
		t.Errorf("svc=kajiya appeared %d times, want 2 (output: %q)", got, plain)
	}

	// And the original handler must not have inherited the attr (immutable).
	buf.Reset()
	r3 := slog.NewRecord(time.Time{}, slog.LevelInfo, "from base", 0)
	if err := base.Handle(context.Background(), r3); err != nil {
		t.Fatalf("Handle r3: %v", err)
	}
	if strings.Contains(stripANSI(buf.String()), "svc=") {
		t.Errorf("base handler unexpectedly carries svc attr: %q", buf.String())
	}
}

func TestPrettyHandler_WithGroup_PrefixesKeys(t *testing.T) {
	var buf bytes.Buffer
	base := NewPrettyHandler(&buf, nil)
	grouped := base.WithGroup("db")
	r := slog.NewRecord(time.Time{}, slog.LevelInfo, "query ran", 0)
	r.AddAttrs(slog.String("query", "SELECT 1"))
	if err := grouped.Handle(context.Background(), r); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	plain := stripANSI(buf.String())
	if !strings.Contains(plain, "db.query=SELECT 1") {
		t.Errorf("expected db.query in output, got %q", plain)
	}
}

func TestPrettyHandler_WithGroup_EmptyNameIsNoop(t *testing.T) {
	base := NewPrettyHandler(&bytes.Buffer{}, nil)
	if got := base.WithGroup(""); got != base {
		t.Errorf("WithGroup(\"\") returned a different handler instance")
	}
}

// TestPrettyHandler_ConcurrentWritesNotInterleaved fires N goroutines, each
// emitting a uniquely-tagged record, then asserts every output line still
// parses as one complete record. The handler holds a mutex around the
// Fprintf chain, so partial interleavings are a regression.
func TestPrettyHandler_ConcurrentWritesNotInterleaved(t *testing.T) {
	var buf bytes.Buffer
	h := NewPrettyHandler(&buf, nil)

	const goroutines = 16
	const perGoroutine = 32
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := range goroutines {
		go func(g int) {
			defer wg.Done()
			for i := range perGoroutine {
				msg := fmt.Sprintf("g=%d i=%d", g, i)
				r := slog.NewRecord(time.Time{}, slog.LevelInfo, msg, 0)
				r.AddAttrs(slog.Int("g", g), slog.Int("i", i))
				if err := h.Handle(context.Background(), r); err != nil {
					t.Errorf("Handle: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if got, want := len(lines), goroutines*perGoroutine; got != want {
		t.Fatalf("got %d lines, want %d", got, want)
	}
	// Every line must contain its own g=N and i=N attrs (the handler renders
	// these as " <cyan>g<reset>=<reset>N<reset>"; just check the substring
	// in stripped form).
	for i, line := range lines {
		plain := stripANSI(line)
		if !strings.Contains(plain, "INF") {
			t.Errorf("line %d missing level token: %q", i, plain)
		}
		if !strings.Contains(plain, " g=") || !strings.Contains(plain, " i=") {
			t.Errorf("line %d missing expected attrs: %q", i, plain)
		}
	}
}
