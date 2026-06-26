// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"context"
	"strings"
	"testing"

	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
)

// TestBuild_DirOutputDepfileRejected verifies that a depfile naming a directory
// output as a dependency is rejected. A depfile entry has no trailing slash, so
// siso cannot recognize it as a directory and would otherwise record it as a
// file dependency that never reruns when the directory's contents change.
// Directory dependencies must be declared in the build graph (here gen/ is an
// order-only input); the depfile naming gen is the error.
func TestBuild_DirOutputDepfileRejected(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)
	setupFiles(t, dir, t.Name(), nil)

	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile:   ".siso_fs_state",
		OutputLocal: func(context.Context, string) bool { return true },
	})
	defer cleanup()

	// consume runs, writes its depfile naming the directory output gen, and the
	// post-run deps check rejects it.
	_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
	const wantErr = "is directory output"
	if err == nil {
		t.Fatalf("build succeeded; want failure with %q", wantErr)
	}
	if !strings.Contains(err.Error(), wantErr) {
		t.Errorf("build err = %v; want it to contain %q", err, wantErr)
	}
}
