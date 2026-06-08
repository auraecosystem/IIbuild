// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"context"
	"testing"
)

// TestInitOutputLocal_DirTargetSlashInvariance checks that the output_local
// predicate gives the same decision for a directory output whether or not it
// carries a trailing slash. The up-to-date flush path (mtimecheck.go) probes
// the slash form taken from the step manifest, while the post-execution path
// (builder.go) probes the slash-stripped form from cmd.OutputDirs; a
// slash-sensitive predicate would otherwise materialize the directory locally
// on one path but not the other, so a directory output's local presence would
// flip between a fresh build and a no-op rebuild.
func TestInitOutputLocal_DirTargetSlashInvariance(t *testing.T) {
	ctx := context.Background()
	// Basenames whose extension each slash-sensitive strategy keys on.
	cases := map[string][]string{
		"greedy":  {"obj/foo.stamp", "obj/bar.o", "obj/baz.pcm"},
		"minimum": {"gen/foo.json", "gen/bar.py", "gen/baz.h"},
	}
	for strategy, dirs := range cases {
		outputLocal, err := initOutputLocal(strategy)
		if err != nil {
			t.Fatalf("initOutputLocal(%q): %v", strategy, err)
		}
		for _, dir := range dirs {
			stripped := outputLocal(ctx, dir)
			slashed := outputLocal(ctx, dir+"/")
			if stripped != slashed {
				t.Errorf("%s: outputLocal(%q)=%t but outputLocal(%q)=%t; decision must not depend on the trailing slash",
					strategy, dir, stripped, dir+"/", slashed)
			}
		}
	}
}
