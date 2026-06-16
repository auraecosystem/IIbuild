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

// TestBuild_DirOutputGranularityChange reproduces ukai's review concern: the
// first build declares a whole-tree directory output genA/, the next build
// declares only the sub-directory genA/deep/. The old genA/x.txt is no longer
// produced and should be cleaned; genA/deep/y.txt should be produced.
func TestBuild_DirOutputGranularityChange(t *testing.T) {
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

	// Build 1: whole-tree output genA/.
	useNinja("build.ninja.0")
	if err := runNinjaTest(""); err != nil {
		t.Fatalf("build genA/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/x.txt")); err != nil {
		t.Fatalf("after build 1, genA/x.txt: %v; want present", err)
	}

	// Build 2: now only genA/deep/ is declared.
	useNinja("build.ninja.1")
	if err := runNinjaTest(""); err != nil {
		t.Fatalf("build genA/deep/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/deep/y.txt")); err != nil {
		t.Errorf("after build 2, genA/deep/y.txt: %v; want present", err)
	}

	// Cleandead should remove the orphaned genA/x.txt (no longer produced).
	if err := runNinjaTest("cleandead"); err != nil {
		t.Fatalf("cleandead: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/x.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("genA/x.txt still present after cleandead (err=%v); orphaned output from the wider dir target was not cleaned", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/deep/y.txt")); err != nil {
		t.Errorf("genA/deep/y.txt missing after cleandead (err=%v); want preserved", err)
	}
}
