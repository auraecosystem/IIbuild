// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"testing"
)

// TestInitOutputLocal_DirDecidedAsUnit checks that a directory output (a path
// with a trailing slash) is decided as a unit by the output_local strategy,
// not classified by its name's file extension; a file with that extension is
// still classified by extension. The trailing slash is the directory marker,
// preserved by hashfs.NeedFlush, and builder and mtimecheck both probe the
// slash form so the decision is consistent across build phases.
func TestInitOutputLocal_DirDecidedAsUnit(t *testing.T) {
	ctx := t.Context()

	greedy, err := initOutputLocal(ctx, "greedy")
	if err != nil {
		t.Fatal(err)
	}
	// greedy keeps everything local except intermediate files.
	if got := greedy(ctx, "obj/foo.stamp"); got {
		t.Errorf(`greedy("obj/foo.stamp")=%t; want false (a .stamp file is an intermediate)`, got)
	}
	if got := greedy(ctx, "obj/foo.stamp/"); !got {
		t.Errorf(`greedy("obj/foo.stamp/")=%t; want true (a directory output is not an intermediate file)`, got)
	}

	minimum, err := initOutputLocal(ctx, "minimum")
	if err != nil {
		t.Fatal(err)
	}
	// minimum keeps only source-like files local.
	if got := minimum(ctx, "gen/foo.h"); !got {
		t.Errorf(`minimum("gen/foo.h")=%t; want true (a .h file is source-like)`, got)
	}
	if got := minimum(ctx, "gen/foo.h/"); got {
		t.Errorf(`minimum("gen/foo.h/")=%t; want false (a directory output is not a source file)`, got)
	}
}
