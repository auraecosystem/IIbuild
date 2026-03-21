// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninjabuild

import (
	"slices"
	"testing"
)

func TestParseDyndepInputsFromBytes(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		output  string
		want    []string
		wantErr bool
	}{
		{
			name:   "basic implicit input",
			data:   "ninja_dyndep_version = 1\nbuild out.txt: dyndep | dd_dep.txt\n",
			output: "out.txt",
			want:   []string{"dd_dep.txt"},
		},
		{
			name:   "multiple implicit inputs",
			data:   "ninja_dyndep_version = 1\nbuild out.txt: dyndep | a.h b.h c.h\n",
			output: "out.txt",
			want:   []string{"a.h", "b.h", "c.h"},
		},
		{
			name:   "no implicit inputs",
			data:   "ninja_dyndep_version = 1\nbuild out.txt: dyndep\n",
			output: "out.txt",
			want:   nil,
		},
		{
			name:   "with implicit output",
			data:   "ninja_dyndep_version = 1\nbuild out.txt | out.imp: dyndep | dep.txt\n",
			output: "out.txt",
			want:   []string{"dep.txt"},
		},
		{
			name:   "output mismatch",
			data:   "ninja_dyndep_version = 1\nbuild other.txt: dyndep | dep.txt\n",
			output: "out.txt",
			want:   nil,
		},
		{
			name:    "missing version",
			data:    "build out.txt: dyndep | dep.txt\n",
			output:  "out.txt",
			wantErr: true,
		},
		{
			name:   "with order-only deps",
			data:   "ninja_dyndep_version = 1\nbuild out.txt: dyndep | impl.h || order.stamp\n",
			output: "out.txt",
			want:   []string{"impl.h"},
		},
		{
			name:   "only order-only deps",
			data:   "ninja_dyndep_version = 1\nbuild out.txt: dyndep || order.stamp\n",
			output: "out.txt",
			want:   nil,
		},
		{
			name:   "crlf line endings",
			data:   "ninja_dyndep_version = 1\r\nbuild out.txt: dyndep | dep.txt\r\n",
			output: "out.txt",
			want:   []string{"dep.txt"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseDyndepInputsFromBytes([]byte(tt.data), tt.output)
			if tt.wantErr {
				if err == nil {
					t.Errorf("parseDyndepInputsFromBytes() error = nil, wantErr = true")
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDyndepInputsFromBytes() error = %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("parseDyndepInputsFromBytes() = %v, want %v", got, tt.want)
			}
		})
	}
}
