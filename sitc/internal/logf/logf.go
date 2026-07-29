// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package logf provides printf-style logging on top of log/slog. Each
// helper checks the level before formatting, so per-operation debug logging
// costs almost nothing when disabled.
package logf

import (
	"context"
	"fmt"
	"log/slog"
)

func logf(level slog.Level, format string, args ...any) {
	l := slog.Default()
	if !l.Enabled(context.Background(), level) {
		return
	}
	l.Log(context.Background(), level, fmt.Sprintf(format, args...))
}

// Debugf logs at debug level. Use it for per-operation chatter.
func Debugf(format string, args ...any) {
	logf(slog.LevelDebug, format, args...)
}

// Infof logs at info level. Use it for lifecycle events.
func Infof(format string, args ...any) {
	logf(slog.LevelInfo, format, args...)
}

// Warnf logs at warn level. Use it for unexpected but tolerated failures.
func Warnf(format string, args ...any) {
	logf(slog.LevelWarn, format, args...)
}

// Errorf logs at error level.
func Errorf(format string, args ...any) {
	logf(slog.LevelError, format, args...)
}
