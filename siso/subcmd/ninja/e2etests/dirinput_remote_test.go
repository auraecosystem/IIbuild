// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/reapitest"
)

// TestBuild_DirInput_Remote runs the dir-input pipeline (unzip into
// a directory output, then mkzip from that directory) against a
// real kajiya backend running unsandboxed local execution. Unlike
// the original Fake-based version, this test exercises the actual
// REAPI flow end to end: input upload, command execution against
// real disk files (python3 + the unzip/mkzip scripts), output
// digest computation, tree upload, and download into siso's hashfs.
func TestBuild_DirInput_Remote(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	tests := []struct {
		name        string
		unzipRemote bool
		mkzipRemote bool
	}{
		{name: "AllRemote", unzipRemote: true, mkzipRemote: true},
		{name: "RemoteUnzip", unzipRemote: true, mkzipRemote: false},
		{name: "RemoteMkzip", unzipRemote: false, mkzipRemote: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testDirInputRemote(t, tt.unzipRemote, tt.mkzipRemote)
		})
	}
}

func testDirInputRemote(t *testing.T, unzipRemote, mkzipRemote bool) {
	ctx := t.Context()
	dir := tempDir(t)

	var ds build.DataSource
	defer func() {
		err := ds.Close(ctx)
		if err != nil {
			t.Error(err)
		}
	}()
	// Real kajiya local executor (unsandboxed). The action runs
	// the actual python3 + unzip.py / mkzip.py against real input
	// files materialized into the kajiya sandbox dir.
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	// Write star config based on which steps are configured remote.
	starConfig := generateStarConfig(unzipRemote, mkzipRemote)
	starPath := filepath.Join(dir, "build/config/siso/main.star")

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			DataSource:  ds,
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		opt.REAPIClient = ds.Client
		opt.OutputLocal = func(context.Context, string) bool { return true }
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(starPath, []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	// The test fixture's input.zip (in testdata) contains:
	//   hello.txt          -> "Hello, world!\n"
	//   subdir/nested.txt  -> "Nested file\n"
	// (See testdata/TestBuild_DirInput_Remote/input.zip.)
	//
	// We assert against these exact contents because real
	// execution materializes the files from the zip rather than
	// fabricating digests.
	helloContent := []byte("Hello, world!\n")
	nestedContent := []byte("Nested file\n")

	t.Logf("-- first build (unzipRemote=%v, mkzipRemote=%v)", unzipRemote, mkzipRemote)
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	t.Logf("first build stats: done=%d skipped=%d remote=%d local=%d", stats.Done, stats.Skipped, stats.Remote, stats.Local)

	wantRemote := 0
	if unzipRemote {
		wantRemote++
	}
	if mkzipRemote {
		wantRemote++
	}
	if stats.Remote != wantRemote {
		t.Errorf("remote=%d; want %d", stats.Remote, wantRemote)
	}

	// Verify extracted file contents on disk.
	wantFiles := map[string][]byte{
		"out/siso/obj/extracted/hello.txt":         helloContent,
		"out/siso/obj/extracted/subdir/nested.txt": nestedContent,
	}
	for fname, want := range wantFiles {
		buf, err := os.ReadFile(filepath.Join(dir, fname))
		if err != nil {
			t.Errorf("readfile(%q): %v", fname, err)
			continue
		}
		if string(buf) != string(want) {
			t.Errorf("%s content=%q; want=%q", fname, buf, want)
		}
	}

	// Verify the repackaged zip exists. Real mkzip ran, so the
	// file is a real zip with real entries; we don't bother
	// inspecting its contents here (the local TestBuild_DirInput
	// covers content invariants for the same scripts).
	_, err = os.ReadFile(filepath.Join(dir, "out/siso/obj/repackaged.zip"))
	if err != nil {
		t.Errorf("readfile repackaged.zip: %v", err)
	}

	t.Logf("-- confirm no-op")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("expected all steps skipped, got skipped=%d total=%d", stats.Skipped, stats.Total)
	}
}

func generateStarConfig(unzipRemote, mkzipRemote bool) string {
	unzipRule := `            {
                "name": "unzip",
                "action": "unzip",`
	if unzipRemote {
		unzipRule += `
                "remote": True,
                "platform_ref": "default",`
	}
	unzipRule += `
            }`

	mkzipRule := `            {
                "name": "mkzip",
                "action": "mkzip",`
	if mkzipRemote {
		mkzipRule += `
                "remote": True,
                "platform_ref": "default",`
	}
	mkzipRule += `
            }`

	config := `load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "platforms": {
            "default": {
                "OSFamily": "Linux",
            },
        },
        "rules": [
` + unzipRule + `,
` + mkzipRule + `,
        ],
    }
    return module(
        "config",
        step_config = json.encode(step_config),
        filegroups = {},
        handlers = {},
    )
`
	return config
}

// readZipEntries opens a zip file and returns name -> content.
func readZipEntries(t *testing.T, path string) map[string]string {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip %s: %v", path, err)
	}
	defer zr.Close()
	out := map[string]string{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		out[filepath.ToSlash(f.Name)] = string(b)
	}
	return out
}

// TestBuild_DirInput_Remote_MkzipContents runs unzip locally and mkzip
// remotely, then asserts the re-zipped output round-trips the original
// files. This exercises a directory output (obj/extracted/) consumed as
// an input by a remote action: the directory's files must reach the
// remote action's input tree.
func TestBuild_DirInput_Remote_MkzipContents(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	ctx := t.Context()
	dir := tempDir(t)

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	starConfig := generateStarConfig(false /*unzipRemote*/, true /*mkzipRemote*/)
	starPath := filepath.Join(dir, "build/config/siso/main.star")

	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(starPath, []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile:   ".siso_fs_state",
		DataSource:  ds,
		OutputLocal: func(context.Context, string) bool { return true },
	})
	defer cleanup()
	opt.REAPIClient = ds.Client
	opt.OutputLocal = func(context.Context, string) bool { return true }

	if _, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{}); err != nil {
		t.Fatalf("ninja err: %v", err)
	}

	got := readZipEntries(t, filepath.Join(dir, "out/siso/obj/repackaged.zip"))
	want := map[string]string{
		"hello.txt":         "Hello, world!\n",
		"subdir/nested.txt": "Nested file\n",
	}
	for name, content := range want {
		if got[name] != content {
			t.Errorf("repackaged.zip[%q] = %q; want %q (dir input not delivered to remote action)", name, got[name], content)
		}
	}
}

// TestBuild_DirOutput_RemoteProducedConsumedLocally locks in that a
// directory output produced REMOTELY with output_local=false is still
// fully available on disk to a LOCAL consumer. The producer does not
// flush it (output_local=false), so the guarantee comes from the
// consumer side: the local mkzip's prepareLocalInputs flushes its
// directory input, and hashFS.Flush expands the directory tree from
// hashfs to disk. This guards against regressing that materialization.
func TestBuild_DirOutput_RemoteProducedConsumedLocally(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	ctx := t.Context()
	dir := tempDir(t)

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	// unzip remote (produces obj/extracted/), mkzip local (consumes it).
	starConfig := generateStarConfig(true /*unzipRemote*/, false /*mkzipRemote*/)
	starPath := filepath.Join(dir, "build/config/siso/main.star")
	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(starPath, []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	// output_local=false: the remote unzip's directory output is NOT
	// flushed to disk by the producer; the local mkzip consuming it
	// pulls it onto disk via prepareLocalInputs -> hashFS.Flush.
	outputLocalFalse := func(context.Context, string) bool { return false }
	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile:   ".siso_fs_state",
		DataSource:  ds,
		OutputLocal: outputLocalFalse,
	})
	defer cleanup()
	opt.REAPIClient = ds.Client
	opt.OutputLocal = outputLocalFalse

	if _, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{}); err != nil {
		t.Fatalf("ninja err: %v", err)
	}

	// The directory output must be available to the local consumer even
	// though output_local=false: the local mkzip's prepareLocalInputs
	// materializes the directory tree from hashfs to disk, and mkzip
	// reads a populated directory.
	got := readZipEntries(t, filepath.Join(dir, "out/siso/obj/repackaged.zip"))
	want := map[string]string{
		"hello.txt":         "Hello, world!\n",
		"subdir/nested.txt": "Nested file\n",
	}
	for name, content := range want {
		if got[name] != content {
			t.Errorf("repackaged.zip[%q] = %q; want %q (remote-only dir output not materialized to disk for the local consumer)", name, got[name], content)
		}
	}
}

// TestBuild_DirOutput_RemoteOutputLocalFalseSkipsDisk verifies that a
// directory output produced remotely with output_local=false is NOT
// materialized to local disk when only remote steps consume it. The
// directory's contents stay in CAS; remote consumers read them via the
// action input tree, so writing them to local disk would be wasted I/O.
func TestBuild_DirOutput_RemoteOutputLocalFalseSkipsDisk(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	ctx := t.Context()
	dir := tempDir(t)

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	// Both steps remote: the directory output is consumed remotely (via
	// the action input tree), so nothing needs it on local disk.
	starConfig := generateStarConfig(true /*unzipRemote*/, true /*mkzipRemote*/)
	starPath := filepath.Join(dir, "build/config/siso/main.star")
	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(starPath, []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	outputLocalFalse := func(context.Context, string) bool { return false }
	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile:   ".siso_fs_state",
		DataSource:  ds,
		OutputLocal: outputLocalFalse,
	})
	defer cleanup()
	opt.REAPIClient = ds.Client
	opt.OutputLocal = outputLocalFalse

	stats, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Remote != 2 {
		t.Errorf("remote=%d; want 2 (both steps remote)", stats.Remote)
	}

	// output_local=false and no local consumer: the directory output's
	// contents must not be written to local disk.
	for _, f := range []string{
		"out/siso/obj/extracted/hello.txt",
		"out/siso/obj/extracted/subdir/nested.txt",
	} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("output_local=false but %q materialized to disk (stat err=%v)", f, err)
		}
	}
}

// TestBuild_DirOutput_RemoteOutputLocalFalseReload is the build-without-
// bytes counterpart of the local reload test: a directory output produced
// remotely with output_local=false keeps its whole subtree in CAS, never
// on disk. On a state reload there is no disk to re-stat from, so every
// entry under the directory -- files AND subdirectories -- must survive as
// a build-without-bytes record. If any is dropped, the consuming step's
// directory input looks changed and re-runs. The second build must be a
// full no-op.
//
// This exercises all three reload layers together: directory entries
// reload not-local (newEntryFromUpdate respects IsLocal), Stat returns a
// cmdhash'd not-on-disk directory instead of reporting it missing, and
// storeDirs stores parents before children so the subtree's cmdhash is not
// orphaned by a concurrent parent-replaces-child store.
func TestBuild_DirOutput_RemoteOutputLocalFalseReload(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	ctx := t.Context()
	dir := tempDir(t)

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	outputLocalFalse := func(context.Context, string) bool { return false }
	runNinja := func(t *testing.T) build.Stats {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			DataSource:  ds,
			OutputLocal: outputLocalFalse,
		})
		defer cleanup()
		opt.REAPIClient = ds.Client
		opt.OutputLocal = outputLocalFalse
		stats, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatalf("ninja err: %v", err)
		}
		return stats
	}

	// Both steps remote: the directory output's contents live in CAS.
	starConfig := generateStarConfig(true /*unzipRemote*/, true /*mkzipRemote*/)
	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(filepath.Join(dir, "build/config/siso/main.star"), []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	notOnDisk := []string{
		"out/siso/obj/extracted/hello.txt",
		"out/siso/obj/extracted/subdir/nested.txt",
	}

	t.Logf("-- first build (output_local=false; dir contents stay in CAS)")
	stats := runNinja(t)
	if stats.Remote != 2 {
		t.Errorf("remote=%d; want 2 (both steps remote)", stats.Remote)
	}
	for _, f := range notOnDisk {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("output_local=false but %q materialized to disk (stat err=%v)", f, err)
		}
	}

	t.Logf("-- second build (state reload): the whole CAS-only directory output survives, so the build is a no-op")
	stats = runNinja(t)
	if stats.Skipped != stats.Total || stats.Remote != 0 {
		t.Errorf("reload not a no-op: done=%d skipped=%d total=%d remote=%d; a build-without-bytes directory output must survive reload so the consumer is not re-triggered", stats.Done, stats.Skipped, stats.Total, stats.Remote)
	}
	for _, f := range notOnDisk {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("after reload, output_local=false but %q materialized to disk (stat err=%v)", f, err)
		}
	}
}

// extractedDirInputFiles is the on-disk content of obj/extracted/ after
// unzipping the TestBuild_DirInput_Remote input.zip fixture.
var extractedDirInputFiles = map[string]string{
	"out/siso/obj/extracted/hello.txt":         "Hello, world!\n",
	"out/siso/obj/extracted/subdir/nested.txt": "Nested file\n",
}

// TestBuild_DirOutput_CleandeadPreservesContents builds a directory
// output remotely (so its inner files are recorded in hashfs with
// cmdhash via entriesFromResult), then runs cleandead. The inner files
// of a live directory output must survive: they are not ninja graph
// nodes, but they belong to the directory target, which is live.
func TestBuild_DirOutput_CleandeadPreservesContents(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	ctx := t.Context()
	dir := tempDir(t)

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	starConfig := generateStarConfig(true /*unzipRemote*/, false /*mkzipRemote*/)
	starPath := filepath.Join(dir, "build/config/siso/main.star")
	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(starPath, []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	run := func(cleandead bool, subtool string) {
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			DataSource:  ds,
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		opt.REAPIClient = ds.Client
		opt.OutputLocal = func(context.Context, string) bool { return true }
		if _, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{
			Cleandead: cleandead,
			Subtool:   subtool,
		}); err != nil {
			t.Fatalf("ninja (cleandead=%v): %v", cleandead, err)
		}
	}

	run(false, "")
	inner := []string{
		"out/siso/obj/extracted/hello.txt",
		"out/siso/obj/extracted/subdir/nested.txt",
	}
	for _, f := range inner {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("after build, %q missing: %v", f, err)
		}
	}

	run(true, "cleandead")
	// "Preserved" must mean byte-intact, not merely present: read the content
	// (from input.zip) back rather than stat'ing.
	for f, want := range extractedDirInputFiles {
		readFileEq(t, filepath.Join(dir, f), want)
	}
}

// TestBuild_DirOutput_CleandeadRemovesWhenTargetGone is the complement
// of the previous test: once the directory-output target leaves the
// build graph, cleandead removes the whole directory (contents
// included).
func TestBuild_DirOutput_CleandeadRemovesWhenTargetGone(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	ctx := t.Context()
	dir := tempDir(t)

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	starConfig := generateStarConfig(true /*unzipRemote*/, false /*mkzipRemote*/)
	starPath := filepath.Join(dir, "build/config/siso/main.star")
	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(starPath, []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	run := func(cleandead bool, subtool string) {
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			DataSource:  ds,
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		opt.REAPIClient = ds.Client
		opt.OutputLocal = func(context.Context, string) bool { return true }
		if _, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{
			Cleandead: cleandead,
			Subtool:   subtool,
		}); err != nil {
			t.Fatalf("ninja (cleandead=%v): %v", cleandead, err)
		}
	}

	run(false, "")
	extracted := filepath.Join(dir, "out/siso/obj/extracted")
	if _, err := os.Stat(extracted); err != nil {
		t.Fatalf("after build, %q missing: %v", extracted, err)
	}

	// Drop the directory-output target from the graph.
	newNinja := "build all: phony\nbuild build.ninja: phony\n"
	if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(newNinja), 0644); err != nil {
		t.Fatal(err)
	}

	run(true, "cleandead")
	if _, err := os.Stat(extracted); !os.IsNotExist(err) {
		t.Errorf("cleandead did not remove dead directory output %q: stat err=%v", extracted, err)
	}
}

// TestBuild_DirOutput_CleandeadPreservesInputOnlyDir guards against data
// loss: a previously-generated directory that is, in the new graph, no
// longer produced but still CONSUMED as an input (a node with OutEdges
// and no InEdge) must not be removed by cleandead. Its files are still
// referenced, and removing them would break the consuming step.
func TestBuild_DirOutput_CleandeadPreservesInputOnlyDir(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	ctx := t.Context()
	dir := tempDir(t)

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	starConfig := generateStarConfig(true /*unzipRemote*/, false /*mkzipRemote*/)
	starPath := filepath.Join(dir, "build/config/siso/main.star")
	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(starPath, []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	run := func(cleandead bool, subtool string) {
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			DataSource:  ds,
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		opt.REAPIClient = ds.Client
		opt.OutputLocal = func(context.Context, string) bool { return true }
		if _, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{
			Cleandead: cleandead,
			Subtool:   subtool,
		}); err != nil {
			t.Fatalf("ninja (cleandead=%v): %v", cleandead, err)
		}
	}

	run(false, "")
	inner := []string{
		"out/siso/obj/extracted/hello.txt",
		"out/siso/obj/extracted/subdir/nested.txt",
	}
	for _, f := range inner {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("after build, %q missing: %v", f, err)
		}
	}

	// New graph: obj/extracted/ is no longer produced by any step but is
	// still consumed as an input by mkzip. It is an input-only dir node
	// (OutEdges, no InEdge) and must be preserved.
	newNinja := `rule mkzip
  command = python3 ../../tools/mkzip.py ${out} ${in_dir}

build obj/repackaged.zip: mkzip obj/extracted/ | ../../tools/mkzip.py
  in_dir = obj/extracted

build all: phony obj/repackaged.zip

build build.ninja: phony
`
	if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(newNinja), 0644); err != nil {
		t.Fatal(err)
	}

	run(true, "cleandead")
	// The still-consumed input dir's files must survive byte-intact.
	for f, want := range extractedDirInputFiles {
		readFileEq(t, filepath.Join(dir, f), want)
	}
}

// runCachedRemoteBuild runs one ninja build of the named testdata against
// the shared kajiya backend ds, with the action cache enabled for read.
// Each call uses a fresh work dir (no carried-over siso state), so a build
// is satisfied either by remote execution (cold cache) or an action-cache
// hit (warm cache). It returns the build stats and the work dir.
func runCachedRemoteBuild(ctx context.Context, t *testing.T, ds build.DataSource, name string) (build.Stats, string) {
	t.Helper()
	dir := tempDir(t)
	setupFiles(t, dir, name, nil)
	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile:   ".siso_fs_state",
		DataSource:  ds,
		OutputLocal: func(context.Context, string) bool { return true },
	})
	defer cleanup()
	bcache, err := build.NewCache(ctx, build.CacheOptions{
		Store:      ds.Cache,
		EnableRead: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	opt.Cache = bcache
	opt.RECacheEnableRead = true
	opt.REAPIClient = ds.Client
	opt.OutputLocal = func(context.Context, string) bool { return true }
	opt.REExecEnable = true
	stats, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	return stats, dir
}

// TestBuild_DirOutputCacheHit exercises siso's action-cache-hit path
// (execRemoteCache -> Cache.GetActionResult -> RecordOutputs) for a step
// that produces BOTH a file output and a directory output.
//
// The second build runs in a fresh dir, so it has no local siso state and
// must satisfy the step from the action cache. The mixed step keeps the
// cache hit from being rejected by validateRemoteActionResult (which
// requires an OutputFile or OutputDirectory).
//
// The directory output's inner files must be present on disk after the
// cache hit, exactly as after a fresh remote execution. Before directory
// outputs were expanded on the recording path, the cache hit recorded only
// the bare directory node and the directory materialized empty.
func TestBuild_DirOutputCacheHit(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)
	ctx := t.Context()

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	// base/input is "hello\n"; genmixed prefixes each output.
	wantContent := map[string]string{
		"out/siso/out.txt":            "FILE:hello\n",
		"out/siso/gen/inner.txt":      "INNER:hello\n",
		"out/siso/gen/sub/nested.txt": "NESTED:hello\n",
	}

	t.Logf("-- first build (populates action cache via remote exec)")
	stats1, dir1 := runCachedRemoteBuild(ctx, t, ds, "TestBuild_DirOutputCacheHit")
	t.Logf("build1: done=%d remote=%d cachehit=%d local=%d", stats1.Done, stats1.Remote, stats1.CacheHit, stats1.Local)
	for f, want := range wantContent {
		readFileEq(t, filepath.Join(dir1, f), want)
	}

	t.Logf("-- second build (fresh dir, no siso state -> must hit the action cache)")
	stats2, dir2 := runCachedRemoteBuild(ctx, t, ds, "TestBuild_DirOutputCacheHit")
	t.Logf("build2: done=%d remote=%d cachehit=%d local=%d", stats2.Done, stats2.Remote, stats2.CacheHit, stats2.Local)
	if stats2.CacheHit == 0 {
		t.Fatalf("build2: expected a cache hit, got cachehit=0 (remote=%d local=%d); cannot exercise the cache-hit dir-output path", stats2.Remote, stats2.Local)
	}
	// The cache hit must restore the directory's inner files WITH their content,
	// not just create empty placeholders (the pre-fix bug materialized the
	// directory empty).
	for f, want := range wantContent {
		readFileEq(t, filepath.Join(dir2, f), want)
	}
}

// TestBuild_DirOnlyCacheHit covers a step whose ONLY output is an EMPTY
// directory. Its result has no OutputFiles -- and expanding the empty tree
// adds none -- so the only evidence of an output is the OutputDirectory.
// validateRemoteActionResult must accept that; otherwise the cache lookup
// is rejected and the step re-executes remotely on every build, defeating
// the shared action cache.
//
// (A non-empty directory output is repopulated into OutputFiles when the
// result is recorded, so it would pass validation regardless; the empty
// case is what isolates the directory-only acceptance.)
func TestBuild_DirOnlyCacheHit(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)
	ctx := t.Context()

	var ds build.DataSource
	defer func() { _ = ds.Close(ctx) }()
	ds.Client = reapitest.NewLocalExec(ctx, t)
	ds.Cache = ds.Client.CacheStore()

	// assertEmptyDir checks the directory output exists on disk and is empty.
	assertEmptyDir := func(t *testing.T, dir string) {
		t.Helper()
		gen := filepath.Join(dir, "out/siso/gen")
		fi, err := os.Stat(gen)
		if err != nil {
			t.Errorf("directory output gen not on disk: %v", err)
			return
		}
		if !fi.IsDir() {
			t.Errorf("gen is not a directory: mode=%v", fi.Mode())
			return
		}
		ents, err := os.ReadDir(gen)
		if err != nil {
			t.Errorf("ReadDir(gen): %v", err)
			return
		}
		if len(ents) != 0 {
			t.Errorf("gen should be empty, has %d entries: %v", len(ents), ents)
		}
	}

	t.Logf("-- first build (remote exec populates the action cache)")
	stats1, dir1 := runCachedRemoteBuild(ctx, t, ds, "TestBuild_DirOnlyCacheHit")
	t.Logf("build1: done=%d remote=%d cachehit=%d local=%d", stats1.Done, stats1.Remote, stats1.CacheHit, stats1.Local)
	assertEmptyDir(t, dir1)

	t.Logf("-- second build (fresh dir, no siso state -> must be a cache HIT, not a re-exec)")
	stats2, dir2 := runCachedRemoteBuild(ctx, t, ds, "TestBuild_DirOnlyCacheHit")
	t.Logf("build2: done=%d remote=%d cachehit=%d local=%d", stats2.Done, stats2.Remote, stats2.CacheHit, stats2.Local)
	if stats2.CacheHit == 0 {
		t.Errorf("build2: cachehit=0 (remote=%d local=%d); a directory-only result must be cacheable, not re-executed every build", stats2.Remote, stats2.Local)
	}
	if stats2.Remote != 0 {
		t.Errorf("build2: remote=%d; want 0 (the dir-only step should be served from cache, not re-run)", stats2.Remote)
	}
	assertEmptyDir(t, dir2)
}
