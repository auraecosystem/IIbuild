// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
)

// TestBuild_CleandeadNestedUnderDir reproduces ukai's review concern: when one
// step produces a directory output (old-style, no trailing slash, so the
// validateDirOutputs guard does not apply) and a different step produces a file
// nested under it, cleandead's OutermostPaths collapses the nested file under
// the still-live directory and never judges it, so a dead nested output is not
// cleaned. This is the chromium mac/ios bundle shape.
func TestBuild_CleandeadNestedUnderDir(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	useNinja := func(src string) {
		t.Helper()
		buf, err := os.ReadFile(filepath.Join(dir, "out/siso", src))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), buf, 0644); err != nil {
			t.Fatal(err)
		}
	}
	runNinjaTest := func(subtool string) error {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{StateFile: ".siso_fs_state"})
		defer cleanup()
		_, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{Cleandead: true, Subtool: subtool})
		return err
	}

	setupFiles(t, dir, t.Name(), nil)
	useNinja("build.ninja.0")

	// First build: pkg/ (dir output) and pkg/extra.txt (separate step) exist.
	if err := runNinjaTest(""); err != nil {
		t.Fatalf("first build: %v", err)
	}
	for _, f := range []string{"out/siso/pkg/base.txt", "out/siso/pkg/extra.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("after first build, stat %s: %v; want it present", f, err)
		}
	}

	// Drop the pkg/extra.txt step: it is now a dead generated file.
	useNinja("build.ninja.1")
	if err := runNinjaTest("cleandead"); err != nil {
		t.Fatalf("cleandead: %v", err)
	}

	// pkg/extra.txt should be removed; pkg/base.txt (the live dir output's own
	// content) must stay.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/pkg/extra.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("pkg/extra.txt still present after cleandead (err=%v); a dead nested output was NOT cleaned (collapsed under the live directory output)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/pkg/base.txt")); err != nil {
		t.Errorf("pkg/base.txt missing after cleandead (err=%v); the live directory output should be preserved", err)
	}
}
