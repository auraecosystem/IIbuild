// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import "testing"

func TestLocallyNeededSet(t *testing.T) {
	var nilSet *LocallyNeededSet
	if !nilSet.Has("anything") {
		t.Errorf("nil set should return true (conservative default)")
	}

	s := NewLocallyNeededSet()
	if !s.Has("not-yet-populated") {
		t.Errorf("unfrozen set should return true (conservative default)")
	}

	s.add("needed/foo.o")
	s.add("needed/bar.o")

	if !s.Has("not-in-map-but-unfrozen") {
		t.Errorf("unfrozen set should still return true even after adds")
	}

	s.Freeze()

	if !s.Has("needed/foo.o") {
		t.Errorf("frozen set: expected Has(foo.o)=true")
	}
	if s.Has("not-needed/baz.o") {
		t.Errorf("frozen set: expected Has(baz.o)=false")
	}
	if got, want := s.Size(), 2; got != want {
		t.Errorf("Size()=%d; want %d", got, want)
	}
}
