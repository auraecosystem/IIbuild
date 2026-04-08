// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package clog

import (
	"testing"

	otelog "go.opentelemetry.io/otel/log"
)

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
