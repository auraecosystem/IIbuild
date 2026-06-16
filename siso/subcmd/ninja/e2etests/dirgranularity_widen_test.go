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

// TestBuild_DirOutputGranularityWiden is the widen counterpart to
// TestBuild_DirOutputGranularityChange: the first build declares the narrow
// sub-directory output genA/deep/, the second widens it to the whole tree
// genA/. Unlike narrowing, widening is self-cleaning and needs no cleandead:
// the producing step owns genA/, so ResetDirOutput wipes the prior tree
// (including the old genA/deep/y.txt) before the rerun, and the new genA/x.txt
// is produced.
func TestBuild_DirOutputGranularityWiden(t *testing.T) {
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
	// Cleandead is OFF: widening is handled by ResetDirOutput alone.
	runNinjaTest := func() error {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{StateFile: ".siso_fs_state"})
		defer cleanup()
		_, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
		return err
	}

	setupFiles(t, dir, t.Name(), nil)

	// Build 1: narrow output genA/deep/.
	useNinja("build.ninja.0")
	if err := runNinjaTest(); err != nil {
		t.Fatalf("build genA/deep/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/deep/y.txt")); err != nil {
		t.Fatalf("after build 1, genA/deep/y.txt: %v; want present", err)
	}

	// Build 2: widen to genA/. ResetDirOutput wipes the whole genA/ tree
	// before the rerun, so the old genA/deep/y.txt is gone even without
	// cleandead, and the new genA/x.txt is produced.
	useNinja("build.ninja.1")
	if err := runNinjaTest(); err != nil {
		t.Fatalf("build genA/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/x.txt")); err != nil {
		t.Errorf("after build 2, genA/x.txt: %v; want present", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/deep/y.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("genA/deep/y.txt still present after widening (err=%v); ResetDirOutput should have wiped the old narrow tree", err)
	}
}
