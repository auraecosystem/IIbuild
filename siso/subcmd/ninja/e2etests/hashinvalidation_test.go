// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/reapitest"
)

func TestBuild_HashInvalidation_Touch(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_Copy", nil)

	// First build: steps should run (not all skipped).
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped; want some steps to run")
	}

	// Confirm no-op.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op build: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Touch source file without changing content.
	t.Log("-- touch source file (no content change)")
	fname := filepath.Join(dir, "file")
	now := time.Now().Add(time.Second)
	if err := os.Chtimes(fname, now, now); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	// Rebuild with hash-invalidation: should skip because content is identical.
	t.Log("-- rebuild with hash-invalidation after touch")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("rebuild after touch: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("hash-invalidation after touch: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}
}

func TestBuild_HashInvalidation_ContentChange(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_Copy", nil)

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Modify source file content.
	t.Log("-- modify source content")
	fname := filepath.Join(dir, "file")
	if err := os.WriteFile(fname, []byte("modified content\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Rebuild: should run the step for the modified file.
	t.Log("-- rebuild after content change")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("expected some steps to run after content change, but all skipped")
	}
}

// TestBuild_HashInvalidation_Restat verifies that when hash-invalidation
// is enabled, output content is compared before/after execution. If an
// intermediate step rewrites its output with identical content, downstream
// steps are skipped.
func TestBuild_HashInvalidation_Restat(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_Restat", nil)

	// First build: all steps run.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped; want some steps to run")
	}

	// No-op build.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op build: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify input: change second line only. The first_line action
	// extracts only the first line, so intermediate output is identical.
	t.Log("-- modify input (second line only)")
	modifyFile(t, dir, "base/input", func(buf []byte) []byte {
		return []byte("first line\nmodified second line\n")
	})

	// Rebuild: intermediate step runs (input changed) but produces
	// same output. With hash-invalidation restat, final step is skipped.
	t.Log("-- rebuild after input change (same intermediate output)")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	// intermediate runs + all(phony) skipped + final skipped = 2 skipped out of 3 total
	if stats.Skipped != 2 {
		t.Errorf("rebuild: skipped=%d; want 2 (all + final skipped)", stats.Skipped)
	}
}

// TestBuild_HashInvalidation_Symlink verifies that symlink outputs are
// compared by target path. When a step runs but reproduces a symlink
// with the same target, downstream steps are skipped.
func TestBuild_HashInvalidation_Symlink(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_Symlink", nil)

	// First build: all steps run.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped; want some steps to run")
	}

	// No-op build: symlink target unchanged, all skipped.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op build: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify symlink target file content. The symlink still points
	// to ../../source, but source has new content and mtime.
	// Without symlink following in inputMtime, this change would
	// be invisible (inputMtime stops at the generated symlink).
	t.Log("-- modify symlink target file content")
	modifyFile(t, dir, "source", func(buf []byte) []byte {
		return []byte("modified content\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("modify target content: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("modify target content: all skipped; want action to run")
	}

	// Change symlink target path → make_symlink cmdhash changes →
	// all steps must rebuild (cmdhash guard prevents suppression).
	t.Log("-- change symlink target path")
	modifyFile(t, dir, "out/siso/build.ninja", func(buf []byte) []byte {
		return bytes.ReplaceAll(buf, []byte("../../source"), []byte("../../source2"))
	})
	if err := os.WriteFile(filepath.Join(dir, "source2"), []byte("other\n"), 0644); err != nil {
		t.Fatal(err)
	}
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("change target path: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("change target path: all skipped; want steps to run")
	}
}

// TestBuild_HashInvalidation_ValidationsDependsOnOutput verifies that
// when hash-invalidation is enabled and a target is rebuilt with identical
// content, its validation step (implicit dep) is correctly skipped.
func TestBuild_HashInvalidation_ValidationsDependsOnOutput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, []string{"out"}, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_ValidationsDependsOnOutput", nil)

	// First build: both out and validate run.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Done != 2 || stats.Total != 2 {
		t.Errorf("first build: done=%d total=%d; want 2", stats.Done, stats.Total)
	}

	// Touch "in" (no content change). Phase 1 reconciles "in" at
	// startup (mtime reset), so out never sees a dirty input.
	// Both out and validate are skipped.
	t.Log("-- touch in (content unchanged → all skipped)")
	touchFile(t, dir, "in")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("touch in: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch in: skipped=%d total=%d; want all skipped; %#v", stats.Skipped, stats.Total, stats)
	}
}

// TestBuild_HashInvalidation_DepInput verifies that hash-invalidation
// correctly handles depfile-discovered inputs. When a header file
// (discovered via deps=gcc .d file) changes content, the step must
// rebuild even though the header is not in TriggerInputs.
func TestBuild_HashInvalidation_DepInput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_DepInput", nil)

	// First build: gcc step runs, discovers foo.h via depfile.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped; want gcc step to run")
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op build: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify header content (depfile-discovered input).
	// The step must rebuild because foo.h content changed.
	t.Log("-- modify header (depfile input)")
	modifyFile(t, dir, "base/foo.h", func(buf []byte) []byte {
		return []byte("#define VALUE 42\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("modify header: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("modify header: all skipped; want gcc step to run")
	}

	// Verify output contains the new header content.
	out, err := os.ReadFile(filepath.Join(dir, "out/siso/obj/foo.o"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("#define VALUE 42")) {
		t.Errorf("output should contain new header; got %q", out)
	}
}

// TestBuild_HashInvalidation_ContentChangePreserveMtime documents a
// known limitation: if a file's content changes but its mtime is
// preserved (e.g., via explicit os.Chtimes), the build system does
// NOT detect the change. This is inherent to the hybrid mtime+hash
// design — mtime is the fast guard, and hash comparison only runs
// when mtime triggers. In practice this scenario is extremely rare
// (requires explicit mtime manipulation after modification).
func TestBuild_HashInvalidation_ContentChangePreserveMtime(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_Copy", nil)

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Modify source content but restore the original mtime.
	// Known limitation: mtime unchanged → hash check never runs →
	// change is not detected.
	t.Log("-- modify content, preserve mtime (known limitation)")
	fname := filepath.Join(dir, "file")
	fi, err := os.Stat(fname)
	if err != nil {
		t.Fatal(err)
	}
	oldMtime := fi.ModTime()
	if err := os.WriteFile(fname, []byte("modified content\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fname, oldMtime, oldMtime); err != nil {
		t.Fatal(err)
	}

	t.Log("-- rebuild (incorrectly skipped — known limitation)")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	// This SHOULD rebuild but doesn't — mtime unchanged means hash
	// check is never reached. Documenting as known limitation.
	if stats.Skipped != stats.Total {
		t.Logf("step ran — limitation may have been fixed")
	}
}

// TestBuild_HashInvalidation_FailedBuild verifies that after a build
// failure, the next build still runs the necessary steps. A failed
// build must not poison the digest cache — if it did, the next build
// would incorrectly skip because "input digests match" even though
// the step never ran successfully with the new inputs.
func TestBuild_HashInvalidation_FailedBuild(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		opt.FailuresAllowed = 10
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_FailedBuild", nil)

	// First build: succeeds.
	t.Log("-- first build (success)")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Fail != 0 {
		t.Fatalf("first build: fail=%d; want 0", stats.Fail)
	}

	// Modify input to cause failure.
	t.Log("-- modify input to cause failure")
	modifyFile(t, dir, "base/input", func([]byte) []byte {
		return []byte("FAIL\n")
	})

	// Second build: copy succeeds but process fails.
	t.Log("-- second build (failure)")
	stats, err = runNinja(t)
	if err == nil {
		t.Fatalf("second build: want error; stats=%#v", stats)
	}
	if stats.Fail == 0 {
		t.Fatalf("second build: fail=%d; want >0", stats.Fail)
	}

	// Third build: same input, should still fail (not skip).
	// This verifies DigestFromDisk doesn't poison the cache.
	t.Log("-- third build (should fail again, not skip)")
	stats, err = runNinja(t)
	if err == nil {
		t.Fatalf("third build: want error (step should run and fail again); stats=%#v", stats)
	}
	if stats.Fail == 0 {
		t.Errorf("third build: fail=%d; want >0 (step should not be skipped)", stats.Fail)
	}

	// Fix the input → build should succeed.
	t.Log("-- fix input")
	modifyFile(t, dir, "base/input", func([]byte) []byte {
		return []byte("fixed\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("fixed build: %v", err)
	}
	if stats.Fail != 0 {
		t.Errorf("fixed build: fail=%d; want 0", stats.Fail)
	}

	// Verify output has the fixed content.
	out, err := os.ReadFile(filepath.Join(dir, "out/siso/gen/final"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "FIXED\n" {
		t.Errorf("output=%q; want FIXED", out)
	}
}

// TestBuild_HashInvalidation_RemovedInput verifies that removing an
// input from build.ninja triggers a rebuild, even when the remaining
// inputs have unchanged content.
func TestBuild_HashInvalidation_RemovedInput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_RemovedInput", nil)

	// First build: concat a.txt + b.txt → gen/out.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped")
	}
	out, err := os.ReadFile(filepath.Join(dir, "out/siso/gen/out"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("bbb")) {
		t.Errorf("first build output should contain bbb; got %q", out)
	}

	// Remove b.txt from build.ninja inputs.
	t.Log("-- remove input b.txt from build.ninja")
	modifyFile(t, dir, "out/siso/build.ninja", func(buf []byte) []byte {
		return bytes.ReplaceAll(buf, []byte(" ../../base/b.txt"), nil)
	})

	// Rebuild: step must run (input removed). Output should NOT
	// contain bbb anymore (only a.txt is concatenated).
	t.Log("-- rebuild after input removal")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("rebuild: all skipped; want step to run (input removed)")
	}
	out, err = os.ReadFile(filepath.Join(dir, "out/siso/gen/out"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("bbb")) {
		t.Errorf("rebuild output should NOT contain bbb; got %q", out)
	}
}

func TestBuild_HashInvalidation_Disabled(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T, enableExperiment bool) (build.Stats, error) {
		t.Helper()
		if enableExperiment {
			build.SetExperimentForTest("hash-invalidation")
			defer build.SetExperimentForTest("")
		}
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_Copy", nil)

	// First build with hash-invalidation to populate digests.
	t.Log("-- first build")
	_, err := runNinja(t, true)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Touch source file.
	t.Log("-- touch source file")
	fname := filepath.Join(dir, "file")
	now := time.Now().Add(time.Second)
	if err := os.Chtimes(fname, now, now); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	// Rebuild WITHOUT hash-invalidation: should rebuild (mtime changed).
	t.Log("-- rebuild without hash-invalidation")
	stats, err := runNinja(t, false)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("expected some steps to run without hash-invalidation, but all skipped")
	}
}

// TestBuild_HashInvalidation_Remote verifies hash-invalidation with
// remote execution using a realistic fake that produces output based
// on input content.
func TestBuild_HashInvalidation_Remote(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T, fakere *reapitest.Fake) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")

		var ds build.DataSource
		defer func() {
			err := ds.Close(ctx)
			if err != nil {
				t.Error(err)
			}
		}()
		ds.Client = reapitest.New(ctx, t, fakere)
		ds.Cache = ds.Client.CacheStore()

		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:  ".siso_fs_state",
			DataSource: ds,
		})
		defer cleanup()
		opt.REAPIClient = ds.Client
		opt.REExecEnable = true
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	// Fake that reads the source file from CAS and produces output
	// with a digest based on input content.
	fakere := &reapitest.Fake{
		ExecuteFunc: func(re *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			tree := reapitest.InputTree{CAS: re.CAS, Root: action.InputRootDigest}
			fn, err := tree.LookupFileNode(ctx, "source")
			if err != nil {
				return &rpb.ActionResult{
					ExitCode:  1,
					StderrRaw: []byte("source not found"),
				}, nil
			}
			// Output digest is derived from input (realistic behavior).
			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "gen/out",
						Digest: fn.Digest,
					},
				},
			}, nil
		},
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_Remote", nil)

	// First build: remote step runs.
	t.Log("-- first build")
	stats, err := runNinja(t, fakere)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Remote != 1 {
		t.Errorf("first build: remote=%d; want 1", stats.Remote)
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err = runNinja(t, fakere)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Touch source (no content change) → skip.
	t.Log("-- touch source")
	touchFile(t, dir, "source")
	stats, err = runNinja(t, fakere)
	if err != nil {
		t.Fatalf("touch: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify source content → must rebuild.
	t.Log("-- modify source content")
	modifyFile(t, dir, "source", func([]byte) []byte {
		return []byte("modified content\n")
	})
	stats, err = runNinja(t, fakere)
	if err != nil {
		t.Fatalf("modify: %v", err)
	}
	if stats.Remote != 1 {
		t.Errorf("modify: remote=%d; want 1 (step should run)", stats.Remote)
	}
}

// TestBuild_HashInvalidation_CmdChange verifies that a command change in
// build.ninja triggers a rebuild even when hash-invalidation is enabled
// and the intermediate input has unchanged content (restat scenario).
//
// Build graph: input → intermediate (first_line) → final (copy/transform)
//
// The scenario: modify input's second line (intermediate output unchanged
// because first_line only extracts line 1) AND change the final step's
// command. The final step must rebuild because its command changed, even
// though its input (intermediate) has the same content.
//
// This tests that hash-invalidation does not bypass the cmdhash
// comparison when inmtime > outmtime due to a regenerated intermediate.
func TestBuild_HashInvalidation_CmdChange(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_CmdChange", nil)

	// First build: first_line extracts "first line", copy produces final.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped; want steps to run")
	}

	out, err := os.ReadFile(filepath.Join(dir, "out/siso/final"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "first line\n" {
		t.Fatalf("first build output=%q; want 'first line\\n'", out)
	}

	// No-op build.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify input's second line (intermediate output stays the same)
	// AND change the final step's command from cp to tr (uppercases).
	// The intermediate step runs (input changed) but produces identical
	// output. The final step's input content is unchanged, BUT its
	// command changed — it must still rebuild.
	t.Log("-- modify input second line + change final command")
	modifyFile(t, dir, "base/input", func([]byte) []byte {
		return []byte("first line\nmodified second line\n")
	})
	modifyFile(t, dir, "out/siso/build.ninja", func(buf []byte) []byte {
		return bytes.ReplaceAll(buf,
			[]byte("command = cp ${in} ${out}"),
			[]byte("command = tr a-z A-Z < ${in} > ${out}"))
	})

	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("cmd change: %v", err)
	}
	// first_line runs (input changed), final must also run (command changed).
	// Only "all" phony should be skipped.
	if stats.Skipped == stats.Total {
		t.Errorf("cmd change: all skipped; want final step to run (command changed)")
	}

	// Verify output reflects the new command (uppercased).
	out, err = os.ReadFile(filepath.Join(dir, "out/siso/final"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "FIRST LINE\n" {
		t.Errorf("cmd change output=%q; want 'FIRST LINE\\n' (new command should have run)", out)
	}
}

// TestBuild_HashInvalidation_EdgeChange verifies that adding or removing
// inputs in build.ninja triggers a rebuild even with hash-invalidation.
func TestBuild_HashInvalidation_EdgeChange(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, []string{"out"}, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_EdgeChange", nil)
	fi, err := os.Stat(filepath.Join(dir, "in"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(`
rule action
  command = python3 ../../action.py --input ${in} --output ${out}

build out: action ../../in | ../../in2
`), 0644); err != nil {
		t.Fatal(err)
	}

	// First build.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Done != 1 || stats.Skipped != 0 {
		t.Errorf("first build: done=%d skipped=%d; want done=1 skipped=0", stats.Done, stats.Skipped)
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Remove in2 from inputs.
	t.Log("-- remove in2 from inputs")
	if err := os.Remove(filepath.Join(dir, "in2")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(`
rule action
  command = python3 ../../action.py --input ${in} --output ${out}

build out: action ../../in
`), 0644); err != nil {
		t.Fatal(err)
	}

	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("remove input: %v", err)
	}
	if stats.Skipped != 0 {
		t.Errorf("remove input: skipped=%d; want 0 (step should run)", stats.Skipped)
	}

	out, err := os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("in2")) {
		t.Errorf("after removal output should not contain in2; got %q", out)
	}

	// Add in3 with old mtime (older than output).
	t.Log("-- add in3 to inputs")
	if err := os.WriteFile(filepath.Join(dir, "in3"), []byte("in3\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "in3"), time.Time{}, fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(`
rule action
  command = python3 ../../action.py --input ${in} --output ${out}

build out: action ../../in | ../../in3
`), 0644); err != nil {
		t.Fatal(err)
	}

	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("add input: %v", err)
	}
	if stats.Skipped != 0 {
		t.Errorf("add input: skipped=%d; want 0 (step should run)", stats.Skipped)
	}

	out, err = os.ReadFile(filepath.Join(dir, "out/siso/out"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("in3")) {
		t.Errorf("after addition output should contain in3; got %q", out)
	}
}

// TestBuild_HashInvalidation_DepInputRemoved verifies that when a
// depfile-discovered header is deleted from disk, the step is not
// skipped by hash-invalidation (the missing input is detected).
func TestBuild_HashInvalidation_DepInputRemoved(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		opt.FailuresAllowed = 10
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_DepInput", nil)

	// First build: discovers foo.h via depfile.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Remove the header. The step must not be skipped — the missing
	// dep input must be detected. The step will fail at execution
	// (compile.py can't open deleted header) but that's OK; the
	// important thing is that hash-invalidation didn't suppress it.
	t.Log("-- remove header")
	if err := os.Remove(filepath.Join(dir, "base/foo.h")); err != nil {
		t.Fatal(err)
	}
	// Also touch the source to trigger mtime dirty.
	touchFile(t, dir, "base/foo.cc")

	stats, err := runNinja(t)
	// The build may fail (compile.py fails), but the step must have run.
	if stats.Skipped == stats.Total {
		t.Errorf("all skipped; want step to attempt to run (dep input removed)")
	}
}

// TestBuild_HashInvalidation_OutputDeleted verifies that deleting an
// output file between builds triggers a rebuild even with hash-invalidation.
func TestBuild_HashInvalidation_OutputDeleted(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_CmdChange", nil)

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Delete the output file.
	t.Log("-- delete output")
	if err := os.Remove(filepath.Join(dir, "out/siso/intermediate")); err != nil {
		t.Fatal(err)
	}

	// Rebuild: must recreate the deleted output.
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("all skipped; want step to run (output deleted)")
	}

	// Verify output was recreated.
	if _, err := os.Stat(filepath.Join(dir, "out/siso/intermediate")); err != nil {
		t.Errorf("output not recreated: %v", err)
	}
}

// TestBuild_HashInvalidation_MultipleOutputs verifies that hash-invalidation
// works correctly for steps with multiple outputs. The step records input
// digests on outputs[0]; downstream steps depending on other outputs must
// still behave correctly.
func TestBuild_HashInvalidation_MultipleOutputs(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_MultipleOutputs", nil)

	// First build.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped")
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Touch input: both multi-output step and downstream should skip.
	t.Log("-- touch input")
	touchFile(t, dir, "base/input")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("touch: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify input: all steps should run.
	t.Log("-- modify input")
	modifyFile(t, dir, "base/input", func([]byte) []byte {
		return []byte("modified\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("modify: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("modify: all skipped; want steps to run")
	}

	// Verify downstream output (depends on gen/out2) has new content.
	out, err := os.ReadFile(filepath.Join(dir, "out/siso/gen/final"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "modified\n" {
		t.Errorf("output=%q; want 'modified\\n'", out)
	}
}

// TestBuild_HashInvalidation_ContentRevert verifies that reverting a
// file's content back to its original triggers a rebuild. The recorded
// digests are from the modified build, so reverting makes them differ.
func TestBuild_HashInvalidation_ContentRevert(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_Copy", nil)

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	original, err := os.ReadFile(filepath.Join(dir, "file"))
	if err != nil {
		t.Fatal(err)
	}

	// Modify content → rebuild.
	t.Log("-- modify content")
	modifyFile(t, dir, "file", func([]byte) []byte {
		return []byte("modified\n")
	})
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("modify: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("modify: all skipped; want step to run")
	}

	// Revert to original content → should rebuild because recorded
	// digests are from the modified build.
	t.Log("-- revert to original")
	modifyFile(t, dir, "file", func([]byte) []byte {
		return original
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("revert: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("revert: all skipped; want step to run (digests differ from modified build)")
	}
}

// TestBuild_HashInvalidation_StateFileReset verifies that deleting the
// state file between builds causes a full rebuild.
func TestBuild_HashInvalidation_StateFileReset(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_Copy", nil)

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Delete state file.
	t.Log("-- delete state file")
	stateFile := filepath.Join(dir, "out/siso/.siso_fs_state")
	if err := os.Remove(stateFile); err != nil {
		t.Fatal(err)
	}

	// Rebuild: everything should run (no previous state).
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("all skipped after state reset; want steps to run")
	}
}

// TestBuild_HashInvalidation_MultipleCycles verifies correctness across
// several incremental build cycles: build → touch → skip → modify → run
// → touch → skip.
func TestBuild_HashInvalidation_MultipleCycles(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_Copy", nil)

	// First build.
	t.Log("-- cycle 1: first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("build 1: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("build 1: all skipped")
	}

	// Touch → skip.
	t.Log("-- cycle 2: touch → skip")
	touchFile(t, dir, "file")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("build 2: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("build 2 (touch): skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify → run.
	t.Log("-- cycle 3: modify → run")
	modifyFile(t, dir, "file", func([]byte) []byte {
		return []byte("version 2\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("build 3: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("build 3 (modify): all skipped; want step to run")
	}

	// Touch again → skip.
	t.Log("-- cycle 4: touch → skip")
	touchFile(t, dir, "file")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("build 4: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("build 4 (touch): skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify again → run.
	t.Log("-- cycle 5: modify → run")
	modifyFile(t, dir, "file", func([]byte) []byte {
		return []byte("version 3\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("build 5: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("build 5 (modify): all skipped; want step to run")
	}

	// Verify final output.
	out, err := os.ReadFile(filepath.Join(dir, "out/siso/gen/file"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "version 3\n" {
		t.Errorf("final output=%q; want 'version 3\\n'", out)
	}

	// One more no-op for good measure.
	t.Log("-- cycle 6: no-op")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("build 6: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("build 6 (no-op): skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

}

// TestBuild_HashInvalidation_AddedInput verifies that adding a new input
// to build.ninja triggers a rebuild even with hash-invalidation, even when
// the new input has an old mtime (older than the output).
func TestBuild_HashInvalidation_AddedInput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_RemovedInput", nil)

	// Modify build.ninja to start with only a.txt.
	if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(`# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

rule concat
  command = cat ${in} > ${out}

build gen/out: concat ../../base/a.txt

build all: phony gen/out

build build.ninja: phony
`), 0644); err != nil {
		t.Fatal(err)
	}

	// First build: concat a.txt only.
	t.Log("-- first build (a.txt only)")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped")
	}
	out, err := os.ReadFile(filepath.Join(dir, "out/siso/gen/out"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("bbb")) {
		t.Errorf("first build should not contain bbb; got %q", out)
	}

	// Add b.txt as input. Give it an old mtime so it's older than
	// the output — the edgehash change must still trigger a rebuild.
	t.Log("-- add b.txt to inputs")
	outInfo, err := os.Stat(filepath.Join(dir, "out/siso/gen/out"))
	if err != nil {
		t.Fatal(err)
	}
	oldTime := outInfo.ModTime().Add(-time.Second)
	if err := os.Chtimes(filepath.Join(dir, "base/b.txt"), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(`# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

rule concat
  command = cat ${in} > ${out}

build gen/out: concat ../../base/a.txt ../../base/b.txt

build all: phony gen/out

build build.ninja: phony
`), 0644); err != nil {
		t.Fatal(err)
	}

	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("add input: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("add input: all skipped; want step to run (input added)")
	}
	out, err = os.ReadFile(filepath.Join(dir, "out/siso/gen/out"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("bbb")) {
		t.Errorf("after addition output should contain bbb; got %q", out)
	}
}

// TestBuild_HashInvalidation_DepInputAdded verifies that when a new
// depfile-discovered header is added, it is properly tracked in
// subsequent builds. After the header is discovered via rebuild, touching
// only the new header (no content change) should be skipped, and modifying
// it should trigger a rebuild.
func TestBuild_HashInvalidation_DepInputAdded(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_DepInputAdded", nil)

	// First build: discovers foo.h via depfile.
	t.Log("-- first build (foo.h only)")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Add a new header and modify source to include it.
	t.Log("-- add bar.h, update source to include it")
	if err := os.WriteFile(filepath.Join(dir, "base/bar.h"), []byte("#define BAR 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	modifyFile(t, dir, "base/foo.cc", func([]byte) []byte {
		return []byte("#include \"foo.h\"\n#include \"bar.h\"\nint main() { return VALUE + BAR; }\n")
	})

	// Rebuild: discovers bar.h, records its digest.
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("rebuild with new header: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("expected step to run (source changed)")
	}

	// Touch only bar.h (no content change) → should skip.
	t.Log("-- touch bar.h (no content change)")
	touchFile(t, dir, "base/bar.h")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("touch bar.h: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch bar.h: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify bar.h content → should rebuild.
	t.Log("-- modify bar.h content")
	modifyFile(t, dir, "base/bar.h", func([]byte) []byte {
		return []byte("#define BAR 99\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("modify bar.h: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("modify bar.h: all skipped; want step to run")
	}
}

// TestBuild_HashInvalidation_DirInputChange verifies that modifying a
// file inside a directory input triggers a rebuild with hash-invalidation
// enabled. Directory inputs use mtime-based detection (dirEffectiveMtime);
// hash-invalidation should not interfere with this.
func TestBuild_HashInvalidation_DirInputChange(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_DirInput", nil)

	// First build: unzip → extracted dir, mkzip → repackaged.zip.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify a file inside the directory output (which is input to mkzip).
	t.Log("-- modify file inside directory")
	modifyFile(t, dir, "out/siso/obj/extracted/hello.txt", func([]byte) []byte {
		return []byte("modified content\n")
	})

	// mkzip should run (directory contents changed, tree digest differs).
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("all skipped; want mkzip to run (dir contents changed)")
	}
}

// TestBuild_HashInvalidation_DirInputTouch verifies that touching a file
// inside a directory input (no content change) is correctly skipped by
// hash-invalidation using tree digests.
func TestBuild_HashInvalidation_DirInputTouch(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_DirInput", nil)

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Touch a file inside the directory (no content change).
	// With tree digests, the mkzip step should be skipped.
	t.Log("-- touch file inside directory (no content change)")
	touchFile(t, dir, "out/siso/obj/extracted/hello.txt")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("touch: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch inside dir: skipped=%d total=%d; want all skipped (tree digest unchanged)", stats.Skipped, stats.Total)
	}
}

// TestBuild_HashInvalidation_DirInputAddFile verifies that adding a file
// to a directory input triggers a rebuild (tree digest changes).
func TestBuild_HashInvalidation_DirInputAddFile(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_DirInput", nil)

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Add a new file to the directory.
	t.Log("-- add file to directory")
	newFile := filepath.Join(dir, "out/siso/obj/extracted/newfile.txt")
	if err := os.WriteFile(newFile, []byte("new file\n"), 0644); err != nil {
		t.Fatal(err)
	}
	touchFile(t, dir, "out/siso/obj/extracted/newfile.txt")

	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("add file: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("add file to dir: all skipped; want mkzip to run (tree digest changed)")
	}
}

// TestBuild_HashInvalidation_DirInputRemoveFile verifies that removing
// a file from a directory input triggers a rebuild (tree digest changes).
func TestBuild_HashInvalidation_DirInputRemoveFile(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_DirInput", nil)

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Remove a file from the directory.
	t.Log("-- remove file from directory")
	if err := os.Remove(filepath.Join(dir, "out/siso/obj/extracted/subdir/nested.txt")); err != nil {
		t.Fatal(err)
	}
	// Touch the directory to ensure mtime change is detected.
	touchFile(t, dir, "out/siso/obj/extracted/subdir")

	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("remove file: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("remove file from dir: all skipped; want mkzip to run (tree digest changed)")
	}
}

// TestBuild_HashInvalidation_SharedInput verifies that when two independent
// steps share the same source file and it's touched (no content change),
// both steps are correctly skipped by hash-invalidation.
func TestBuild_HashInvalidation_SharedInput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_SharedInput", nil)

	// First build: both copy steps run.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped")
	}

	// No-op.
	t.Log("-- no-op")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Touch shared source (no content change) → both should skip.
	t.Log("-- touch shared source")
	touchFile(t, dir, "source")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("touch: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch: skipped=%d total=%d; want all skipped (both steps share same input)", stats.Skipped, stats.Total)
	}

	// Modify shared source → both should run.
	t.Log("-- modify shared source")
	modifyFile(t, dir, "source", func([]byte) []byte {
		return []byte("new content\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("modify: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("modify: all skipped; want both steps to run")
	}

	// Verify both outputs have new content.
	for _, name := range []string{"gen/out1", "gen/out2"} {
		out, err := os.ReadFile(filepath.Join(dir, "out/siso", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if string(out) != "new content\n" {
			t.Errorf("%s=%q; want 'new content\\n'", name, out)
		}
	}
}

// TestBuild_HashInvalidation_OverlappingInputs verifies that hash-
// invalidation correctly handles inputs that appear in both
// TriggerInputs (from build.ninja) and DepInputs (from depfile).
// The source file foo.cc is listed as an explicit input AND appears
// in the gcc depfile. Without deduplication in stepDigestCheck, the
// input would be counted twice, causing checked > len(recorded)
// and a false rebuild.
func TestBuild_HashInvalidation_OverlappingInputs(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_OverlappingInputs", nil)

	// First build: gcc step runs. foo.h is listed as an order-only dep
	// in build.ninja (TriggerInputs) AND discovered via depfile
	// (DepInputs), creating a genuine overlap.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Touch foo.h (no content change). foo.h is in both TriggerInputs
	// and DepInputs — without deduplication in stepDigestCheck, the
	// count check (checked != len(recorded)) would force a rebuild.
	t.Log("-- touch foo.h (overlapping trigger+dep input)")
	touchFile(t, dir, "base/foo.h")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("touch: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch overlapping input: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}
}

// TestBuild_HashInvalidation_SameSizeContent verifies that a content
// change with matching file size is detected. This is inspired by
// Bazel's testUptodateCheckChangeContentAndResetMetadataWithMatchingSize.
// Even though the file size is identical, the digest differs.
func TestBuild_HashInvalidation_SameSizeContent(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_Copy", nil)

	// Write a known-size file.
	fname := filepath.Join(dir, "file")
	if err := os.WriteFile(fname, []byte("aaaa\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// First build.
	t.Log("-- first build")
	_, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}

	// Modify content but keep the same byte count → must rebuild.
	t.Log("-- modify content, same size")
	modifyFile(t, dir, "file", func([]byte) []byte {
		return []byte("bbbb\n") // same 5 bytes
	})
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("same-size modify: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("same-size modify: all skipped; want step to run (content differs)")
	}

	out, err := os.ReadFile(filepath.Join(dir, "out/siso/gen/file"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "bbbb\n" {
		t.Errorf("output=%q; want 'bbbb\\n'", out)
	}
}

// TestBuild_HashInvalidation_Generator verifies that generator rules
// bypass the cmdhash check in hash-invalidation. When a generator rule's
// command changes but input content is the same, hash-invalidation should
// still skip the rebuild (generators are expected to change their command).
func TestBuild_HashInvalidation_Generator(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_Generator", nil)

	// First build.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped")
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Touch source (no content change) → should skip.
	t.Log("-- touch source (no content change)")
	touchFile(t, dir, "source")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("touch: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Change the generator command but keep inputs the same.
	// Generator rules bypass the cmdhash check, so hash-invalidation
	// should still compare input digests and skip the rebuild.
	t.Log("-- change generator command (inputs unchanged)")
	modifyFile(t, dir, "out/siso/build.ninja", func(buf []byte) []byte {
		return bytes.ReplaceAll(buf,
			[]byte("command = cp ${in} ${out}"),
			[]byte("command = cat ${in} > ${out}"))
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("cmd change: %v", err)
	}
	// Generator with hash-invalidation: command changed but input
	// content is the same. Should skip because generators bypass cmdhash.
	if stats.Skipped != stats.Total {
		t.Errorf("generator cmd change: skipped=%d total=%d; want all skipped (generator bypasses cmdhash)", stats.Skipped, stats.Total)
	}

	// Modify source content → must rebuild even for generators.
	t.Log("-- modify source content")
	modifyFile(t, dir, "source", func([]byte) []byte {
		return []byte("modified\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("modify: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("modify: all skipped; want generator step to run")
	}
}

// TestBuild_HashInvalidation_Handler verifies that hash-invalidation
// works correctly for steps using Starlark handlers. Handlers execute
// in-process (freshDeps is nil), so recordStepDigests falls back to
// DepInputs() for dep input recording.
func TestBuild_HashInvalidation_Handler(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		build.SetExperimentForTest("hash-invalidation")
		defer build.SetExperimentForTest("")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_HashInvalidation_Handler", nil)

	// First build: handler copies source → gen/out.
	t.Log("-- first build")
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Fatalf("first build: all skipped; want handler to run")
	}

	// No-op.
	t.Log("-- no-op build")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("no-op: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("no-op: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Touch source (no content change) → handler step should skip.
	t.Log("-- touch source (no content change)")
	touchFile(t, dir, "source")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("touch: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("touch: skipped=%d total=%d; want all skipped", stats.Skipped, stats.Total)
	}

	// Modify source content → handler must re-run.
	t.Log("-- modify source content")
	modifyFile(t, dir, "source", func([]byte) []byte {
		return []byte("modified\n")
	})
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("modify: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("modify: all skipped; want handler to run")
	}

	// Verify output has new content.
	out, err := os.ReadFile(filepath.Join(dir, "out/siso/gen/out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "modified\n" {
		t.Errorf("output=%q; want 'modified\\n'", out)
	}
}