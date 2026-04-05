// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fusesandbox

import (
	"fmt"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestRecorderBasic(t *testing.T) {
	r := NewAccessRecorder()
	r.Record("src/base/strings.cc")
	r.Record("src/base/strings.h")
	r.Record("src/base/strings.cc") // duplicate

	if got, want := r.ObservedPaths(), []string{"src/base/strings.cc", "src/base/strings.h"}; !cmp.Equal(got, want) {
		t.Errorf("ObservedPaths() = %v, want %v", got, want)
	}
}

func TestRecorderEmpty(t *testing.T) {
	r := NewAccessRecorder()
	if got := r.ObservedPaths(); len(got) != 0 {
		t.Errorf("ObservedPaths() = %v, want empty", got)
	}
}

func TestRecorderConcurrent(t *testing.T) {
	r := NewAccessRecorder()
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			for j := range 10 {
				r.Record(fmt.Sprintf("g%d/f%d.cc", i, j))
			}
		})
	}
	wg.Wait()

	paths := r.ObservedPaths()
	if got, want := len(paths), 1000; got != want {
		t.Errorf("len(ObservedPaths()) = %d, want %d", got, want)
	}
}

func TestRecorderSlashNormalization(t *testing.T) {
	r := NewAccessRecorder()
	r.Record("src\\base\\strings.cc") // backslash
	r.Record("src/base/strings.cc")   // forward slash

	if got, want := r.ObservedPaths(), []string{"src/base/strings.cc"}; !cmp.Equal(got, want) {
		t.Errorf("ObservedPaths() = %v, want %v", got, want)
	}
}
