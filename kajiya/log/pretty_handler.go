// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package log

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
)

const (
	timeFormat = "15:04"

	reset  = "\033[0m"
	red    = "\033[31m"
	green  = "\033[32m"
	yellow = "\033[33m"
	blue   = "\033[34m"
	purple = "\033[35m"
	cyan   = "\033[36m"
	white  = "\033[37m"
	gray   = "\033[90m"
)

type PrettyHandler struct {
	opts              slog.HandlerOptions
	w                 io.Writer
	mu                *sync.Mutex
	preformattedAttrs []byte
	groupPrefix       string
}

func NewPrettyHandler(w io.Writer, opts *slog.HandlerOptions) *PrettyHandler {
	if opts == nil {
		opts = &slog.HandlerOptions{}
	}
	return &PrettyHandler{
		opts: *opts,
		w:    w,
		mu:   &sync.Mutex{},
	}
}

func (h *PrettyHandler) Enabled(ctx context.Context, level slog.Level) bool {
	minLevel := slog.LevelInfo
	if h.opts.Level != nil {
		minLevel = h.opts.Level.Level()
	}
	return level >= minLevel
}

func (h *PrettyHandler) Handle(ctx context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	level := r.Level.String()
	levelColor := reset

	switch r.Level {
	case slog.LevelDebug:
		level = "DBG"
		levelColor = white
	case slog.LevelInfo:
		level = "INF"
		levelColor = green
	case slog.LevelWarn:
		level = "WRN"
		levelColor = yellow
	case slog.LevelError:
		level = "ERR"
		levelColor = red
	}

	timestamp := r.Time.Format(timeFormat)

	// Format: Time Level Message Key=Value ...
	// Example: 15:41 INF Starting listener listen=:8080 pid=37556
	_, err := fmt.Fprintf(h.w, "%s%s%s %s%s%s %s",
		gray, timestamp, reset,
		levelColor, level, reset,
		r.Message,
	)
	if err != nil {
		return err
	}

	// Write preformatted attributes
	if len(h.preformattedAttrs) > 0 {
		_, err = h.w.Write(h.preformattedAttrs)
		if err != nil {
			return err
		}
	}

	// Process record attributes
	r.Attrs(func(attr slog.Attr) bool {
		h.printAttr(attr, h.groupPrefix)
		return true
	})

	_, err = fmt.Fprintln(h.w)
	return err
}

func (h *PrettyHandler) printAttr(attr slog.Attr, groupPrefix string) {
	if attr.Key == "" {
		return
	}

	key := groupPrefix + attr.Key
	val := attr.Value.Resolve()
	valueColor := reset
	if key == "error" {
		valueColor = red
	}

	valStr := fmt.Sprintf("%+v", val.Any())
	_, _ = fmt.Fprintf(h.w, " %s%s%s=%s%s%s", cyan, key, reset, valueColor, valStr, reset)
}

func (h *PrettyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	newH := *h
	// Formatted attributes are appended to preformattedAttrs
	var sb strings.Builder
	tempH := &PrettyHandler{
		w: &sb,
	}
	for _, attr := range attrs {
		tempH.printAttr(attr, h.groupPrefix)
	}

	oldLen := len(newH.preformattedAttrs)
	newH.preformattedAttrs = append(newH.preformattedAttrs[:oldLen:oldLen], []byte(sb.String())...)
	return &newH
}

func (h *PrettyHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	newH := *h
	newH.groupPrefix += name + "."
	return &newH
}
