// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
)

// TestBuild_DirOutputOrphanLingersWithoutCleandead documents the default
// behaviour that is the flip side of TestBuild_DirOutputGranularityChange: when
// a directory output narrows (genA/ -> genA/deep/) and cleandead is NOT run,
// the orphaned member of the old wider output (genA/x.txt) is left on disk. The
// second build's step only owns genA/deep/, so ResetDirOutput wipes only that
// sub-tree and nothing reclaims genA/x.txt; only a cleandead pass would (see
// TestBuild_DirOutputGranularityChange).
func TestBuild_DirOutputOrphanLingersWithoutCleandead(t *testing.T) {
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
	// Cleandead is OFF (the default), so dead outputs are not reclaimed.
	runNinjaTest := func() error {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{StateFile: ".siso_fs_state"})
		defer cleanup()
		_, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
		return err
	}

	setupFiles(t, dir, t.Name(), nil)

	// Build 1: whole-tree output genA/.
	useNinja("build.ninja.0")
	if err := runNinjaTest(); err != nil {
		t.Fatalf("build genA/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/x.txt")); err != nil {
		t.Fatalf("after build 1, genA/x.txt: %v; want present", err)
	}

	// Build 2: narrow to genA/deep/, no cleandead. The step only owns
	// genA/deep/, so the old genA/x.txt is left untouched.
	useNinja("build.ninja.1")
	if err := runNinjaTest(); err != nil {
		t.Fatalf("build genA/deep/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/deep/y.txt")); err != nil {
		t.Errorf("after build 2, genA/deep/y.txt: %v; want present", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out/siso/genA/x.txt")); err != nil {
		t.Errorf("genA/x.txt missing after narrowing without cleandead (err=%v); the orphan should linger until cleandead runs", err)
	}
}
