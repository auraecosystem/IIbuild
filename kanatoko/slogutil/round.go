// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package slogutil provides utility slog handlers.
package slogutil

import (
	"context"
	"log/slog"
	"math"
	"time"
)

// RoundingHandler wraps an slog.Handler and rounds all float64 values to 2
// decimal places and truncates time.Duration values to milliseconds.
type RoundingHandler struct {
	inner slog.Handler
}

// NewRoundingHandler returns an slog.Handler that wraps inner, rounding
// float64 values to 2 decimal places and truncating durations for display.
func NewRoundingHandler(inner slog.Handler) *RoundingHandler {
	return &RoundingHandler{inner: inner}
}

func (h *RoundingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *RoundingHandler) Handle(ctx context.Context, r slog.Record) error {
	var attrs []slog.Attr
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, roundAttr(a))
		return true
	})
	newRecord := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	newRecord.AddAttrs(attrs...)
	return h.inner.Handle(ctx, newRecord)
}

func (h *RoundingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	rounded := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		rounded[i] = roundAttr(a)
	}
	return &RoundingHandler{inner: h.inner.WithAttrs(rounded)}
}

func (h *RoundingHandler) WithGroup(name string) slog.Handler {
	return &RoundingHandler{inner: h.inner.WithGroup(name)}
}

func roundAttr(a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindFloat64:
		a.Value = slog.Float64Value(math.Round(a.Value.Float64()*100) / 100)
	case slog.KindDuration:
		a.Value = slog.DurationValue(roundDuration(a.Value.Duration()))
	case slog.KindGroup:
		attrs := a.Value.Group()
		rounded := make([]slog.Attr, len(attrs))
		for i, ga := range attrs {
			rounded[i] = roundAttr(ga)
		}
		a.Value = slog.GroupValue(rounded...)
	default:
		// Nothing to do.
	}
	return a
}

// roundDuration rounds d so that it has at most 2 fractional digits in
// whatever unit time.Duration.String() would pick for it.
func roundDuration(d time.Duration) time.Duration {
	switch {
	case d >= time.Second:
		return d.Round(10 * time.Millisecond)
	case d >= time.Millisecond:
		return d.Round(10 * time.Microsecond)
	case d >= time.Microsecond:
		return d.Round(10 * time.Nanosecond)
	default:
		return d
	}
}
