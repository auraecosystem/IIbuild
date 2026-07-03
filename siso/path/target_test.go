// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import "testing"

func TestParseTarget(t *testing.T) {
	tests := []struct {
		in       string
		wantPath Path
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
		// Absolute directory target.
		{"/abs/dir/", "/abs/dir", true},
	}
	for _, tt := range tests {
		got := ParseTarget(tt.in)
		if got.Path() != tt.wantPath || got.IsDir() != tt.wantDir {
			t.Errorf("ParseTarget(%q) = {%q, dir=%v}, want {%q, dir=%v}",
				tt.in, got.Path(), got.IsDir(), tt.wantPath, tt.wantDir)
		}
	}
}

func TestTargetString(t *testing.T) {
	tests := []struct {
		tgt  Target
		want string
	}{
		{FileTarget("out/gen/foo.h"), "out/gen/foo.h"},
		{DirTarget("out/gen"), "out/gen/"},
		{FileTarget(""), ""},
	}
	for _, tt := range tests {
		if got := tt.tgt.String(); got != tt.want {
			t.Errorf("%#v.String() = %q, want %q", tt.tgt, got, tt.want)
		}
	}
}

// TestTargetStringRoundTrip pins that ParseTarget inverts String for
// clean targets, so a target can cross an external string contract
// (ninja log) and come back identical.
func TestTargetStringRoundTrip(t *testing.T) {
	targets := []Target{
		FileTarget("out/gen/foo.h"),
		DirTarget("out/gen"),
		FileTarget("a"),
		DirTarget("a"),
	}
	for _, tgt := range targets {
		if got := ParseTarget(tgt.String()); got != tgt {
			t.Errorf("ParseTarget(%q) = %#v, want %#v", tgt.String(), got, tgt)
		}
	}
}

// TestTargetIdentityIsPath documents the identity rule: a file target
// and a directory target naming the same path share one canonical Path,
// which is the map-key form. Target values themselves compare unequal
// across kinds, which is why maps must key on Path().
func TestTargetIdentityIsPath(t *testing.T) {
	f := FileTarget("gen")
	d := DirTarget("gen")
	if f.Path() != d.Path() {
		t.Errorf("FileTarget and DirTarget canonical paths differ: %q vs %q", f.Path(), d.Path())
	}
	if f == d {
		t.Error("FileTarget(\"gen\") == DirTarget(\"gen\"); kinds must be distinguishable on the Target value")
	}
}
