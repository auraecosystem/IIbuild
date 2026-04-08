// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package clog is a test for clog package.
package clog

import (
	"fmt"
	"sync"
	"testing"

	"cloud.google.com/go/logging"
	otelog "go.opentelemetry.io/otel/log"
)

func testFormater(e logging.Entry) string {
	id := e.Labels["id"]

	if id == "" {
		return fmt.Sprintf("%v", e.Payload)
	}
	return fmt.Sprintf("%s %v", id, e.Payload)
}

func Test(t *testing.T) {
	ctx := t.Context()

	l := FromContext(ctx)
	defer l.Close()

	Infof(ctx, "Info")
	Warningf(ctx, "Warning")
	Errorf(ctx, "Error")

	l.Formatter = testFormater

	var wg sync.WaitGroup
	wg.Go(func() {
		cctx := NewSpan(ctx, "trace1", "span1", map[string]string{
			"id": "id1"})

		Infof(cctx, "Child Info")
		Warningf(cctx, "Child Warning")
		Errorf(cctx, "Child Error")
	})

	wg.Go(func() {
		cctx := NewSpan(ctx, "trace2", "span2", map[string]string{
			"id": "id2"})

		Infof(cctx, "Child Info")
		Warningf(cctx, "Child Warning")
		Errorf(cctx, "Child Error")
	})
	wg.Wait()

	// TODO(b/267409605): Add assertions to check for the generated log contents.
}

func TestToOtelValue(t *testing.T) {
	tests := []struct {
		name  string
		input any
		want  otelog.Value
	}{
		{
			name:  "string",
			input: "hello",
			want:  otelog.StringValue("hello"),
		},
		{
			name:  "bool",
			input: true,
			want:  otelog.BoolValue(true),
		},
		{
			name:  "float64",
			input: 1.23,
			want:  otelog.Float64Value(1.23),
		},
		{
			name:  "int64",
			input: int64(123),
			want:  otelog.Int64Value(123),
		},
		{
			name:  "int",
			input: 123,
			want:  otelog.Int64Value(123),
		},
		{
			name:  "[]byte",
			input: []byte("abc"),
			want:  otelog.BytesValue([]byte("abc")),
		},
		{
			name:  "[]string",
			input: []string{"a", "b"},
			want:  otelog.SliceValue(otelog.StringValue("a"), otelog.StringValue("b")),
		},
		{
			name:  "[]any",
			input: []any{"a", 123},
			want:  otelog.SliceValue(otelog.StringValue("a"), otelog.Int64Value(123)),
		},
		{
			name:  "[]any recursive",
			input: []any{"a", []any{"b"}},
			want:  otelog.SliceValue(otelog.StringValue("a"), otelog.SliceValue(otelog.StringValue("b"))),
		},
		{
			name:  "map",
			input: map[string]any{"key": "value"},
			want:  otelog.MapValue(otelog.KeyValue{Key: "key", Value: otelog.StringValue("value")}),
		},
		{
			name:  "fallback",
			input: []int{1, 2}, // will be stringified by fmt.Sprintf("%v")
			want:  otelog.StringValue("[1 2]"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := toOtelValue(tc.input)
			if !got.Equal(tc.want) {
				t.Errorf("toOtelValue(%v) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}
