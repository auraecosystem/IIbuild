// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package artifact

import (
	"testing"

	"go.chromium.org/build/siso/path"
)

func TestParse(t *testing.T) {
	tests := []struct {
		in       string
		wantPath path.Path
		wantDir  bool
	}{
		{"out/gen/foo.h", "out/gen/foo.h", false},
		{"out/gen/", "out/gen", true},
		{"gen/", "gen", true},
		// Un-cleaned input is normalized; the trailing slash still
		// declares the kind.
		{"out//gen/", "out/gen", true},
		{"./out/foo", "out/foo", false},
		// A bare "/" is the root path, not a directory declaration.
		{"/", "/", false},
		{"", "", false},
		// Absolute directory artifact.
		{"/abs/dir/", "/abs/dir", true},
	}
	for _, tt := range tests {
		got := Parse(tt.in)
		if got.Path() != tt.wantPath || got.IsDir() != tt.wantDir {
			t.Errorf("Parse(%q) = {%q, dir=%v}, want {%q, dir=%v}",
				tt.in, got.Path(), got.IsDir(), tt.wantPath, tt.wantDir)
		}
	}
}

func TestTargetString(t *testing.T) {
	tests := []struct {
		tgt  Artifact
		want string
	}{
		{File("out/gen/foo.h"), "out/gen/foo.h"},
		{Dir("out/gen"), "out/gen/"},
		{File(""), ""},
	}
	for _, tt := range tests {
		if got := tt.tgt.String(); got != tt.want {
			t.Errorf("%#v.String() = %q, want %q", tt.tgt, got, tt.want)
		}
	}
}

// TestTargetStringRoundTrip pins that Parse inverts String for
// clean targets, so a target can cross an external string contract
// (ninja log) and come back identical.
func TestTargetStringRoundTrip(t *testing.T) {
	targets := []Artifact{
		File("out/gen/foo.h"),
		Dir("out/gen"),
		File("a"),
		Dir("a"),
	}
	for _, tgt := range targets {
		if got := Parse(tgt.String()); got != tgt {
			t.Errorf("Parse(%q) = %#v, want %#v", tgt.String(), got, tgt)
		}
	}
}

// TestTargetIdentityIsPath documents the identity rule: a file artifact
// and a directory artifact naming the same path share one canonical path.Path,
// which is the map-key form. Artifact values themselves compare unequal
// across kinds, which is why maps must key on path.Path().
func TestTargetIdentityIsPath(t *testing.T) {
	f := File("gen")
	d := Dir("gen")
	if f.Path() != d.Path() {
		t.Errorf("File and Dir canonical paths differ: %q vs %q", f.Path(), d.Path())
	}
	if f == d {
		t.Error("File(\"gen\") == Dir(\"gen\"); kinds must be distinguishable on the Artifact value")
	}
}
