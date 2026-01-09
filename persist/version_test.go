// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package persist

import (
	"reflect"
	"strings"
	"testing"
)

// SchemaString generates a unique string representation for the schema of a Go data structure.
func SchemaString[T any]() string {
	var sb strings.Builder
	var t T
	buildSchemaString(&sb, reflect.TypeOf(t), make(map[reflect.Type]struct{}))
	return sb.String()
}

type TestStruct struct {
	ptr *int32
	bytes []byte
	array [2]int
	s string
	m map[string]int
}

type RecursiveA struct {
	b *RecursiveB
}

type RecursiveB struct {
	a *RecursiveA
}

func TestSchemaString(t *testing.T) {
	for _, tc := range []struct{
		name string
		got string
		want string
		gotVersion uint64
		wantVersion uint64
	}{
		{
			name: "TestStruct",
			got: SchemaString[TestStruct](),
			want: "go.chromium.org/build/persist.TestStruct{ptr: *int32, bytes: []uint8, array: [2]int, s: string, m: map}",
			gotVersion: SchemaVersion[TestStruct](),
			wantVersion: 3537224447322716690,
		},
		{
			name: "RecursiveA",
			got: SchemaString[RecursiveA](),
			want: "go.chromium.org/build/persist.RecursiveA{b: *go.chromium.org/build/persist.RecursiveB{a: *go.chromium.org/build/persist.RecursiveA}}",
			gotVersion: SchemaVersion[RecursiveA](),
			wantVersion: 1588320801184762220,
		},
	} {
		if tc.got != tc.want {
			t.Errorf("%s:\ngot  %s\nwant %s", tc.name, tc.got, tc.want)
		}
		if tc.gotVersion != tc.wantVersion {
			t.Errorf("SchemaVersion[%s]() = %d, want %d", tc.name, tc.gotVersion, tc.wantVersion)
		}
	}
}