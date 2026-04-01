// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
)

func TestBuild_DirInput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	runNinjaTest := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	t.Logf("-- setup workspace")
	setupFiles(t, dir, t.Name(), nil)

	t.Logf("-- first build")
	stats, err := runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	t.Logf("first build stats: done=%d skipped=%d local=%d", stats.Done, stats.Skipped, stats.Local)

	// Verify extracted files exist.
	for _, fname := range []string{
		"out/siso/obj/extracted/hello.txt",
		"out/siso/obj/extracted/subdir/nested.txt",
	} {
		_, err := os.Stat(filepath.Join(dir, fname))
		if err != nil {
			t.Errorf("stat(%q)=%v; want nil error", fname, err)
		}
	}
	// Verify repackaged zip exists.
	_, err = os.Stat(filepath.Join(dir, "out/siso/obj/repackaged.zip"))
	if err != nil {
		t.Errorf("stat repackaged.zip=%v; want nil error", err)
	}

	t.Logf("-- confirm no-op")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Done != stats.Total || stats.Local != 0 || stats.Skipped != stats.Total {
		t.Errorf("ninja confirm no-op error: done=%d local=%d skipped=%d total=%d; want all skipped", stats.Done, stats.Local, stats.Skipped, stats.Total)
	}

	t.Logf("-- modify file inside extracted directory")
	// Modify a file inside the directory output to simulate external change.
	// The mkzip step should re-run because its directory input changed.
	modifyFile(t, dir, "out/siso/obj/extracted/hello.txt", func(old []byte) []byte {
		return []byte("Modified content\n")
	})

	t.Logf("-- rebuild after dir modification")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	// The unzip step should be skipped (input.zip unchanged).
	// The mkzip step should run (directory contents changed).
	if stats.Skipped == stats.Total {
		t.Errorf("expected some steps to run after dir modification, but all were skipped")
	}
	t.Logf("rebuild stats: done=%d skipped=%d local=%d", stats.Done, stats.Skipped, stats.Local)

	t.Logf("-- confirm no-op again")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Done != stats.Total || stats.Local != 0 || stats.Skipped != stats.Total {
		t.Errorf("ninja confirm no-op error: done=%d local=%d skipped=%d total=%d; want all skipped", stats.Done, stats.Local, stats.Skipped, stats.Total)
	}

	t.Logf("-- add file inside extracted directory")
	newFile := filepath.Join(dir, "out/siso/obj/extracted/newfile.txt")
	err = os.WriteFile(newFile, []byte("new file\n"), 0644)
	if err != nil {
		t.Fatalf("write newfile.txt: %v", err)
	}
	// Ensure mtime is distinct.
	err = os.Chtimes(newFile, time.Time{}, time.Now().Add(time.Second))
	if err != nil {
		t.Fatalf("chtimes newfile.txt: %v", err)
	}

	t.Logf("-- rebuild after file added to dir")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("expected some steps to run after file added to dir, but all were skipped")
	}
	t.Logf("rebuild stats: done=%d skipped=%d local=%d", stats.Done, stats.Skipped, stats.Local)

	t.Logf("-- delete file inside extracted directory")
	err = os.Remove(filepath.Join(dir, "out/siso/obj/extracted/hello.txt"))
	if err != nil {
		t.Fatalf("remove hello.txt: %v", err)
	}

	t.Logf("-- rebuild after file deleted from dir")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Skipped == stats.Total {
		t.Errorf("expected some steps to run after file deleted from dir, but all were skipped")
	}
	t.Logf("rebuild stats: done=%d skipped=%d local=%d", stats.Done, stats.Skipped, stats.Local)

	t.Logf("-- confirm no-op after deletion rebuild")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Done != stats.Total || stats.Local != 0 || stats.Skipped != stats.Total {
		t.Errorf("ninja confirm no-op error: done=%d local=%d skipped=%d total=%d; want all skipped", stats.Done, stats.Local, stats.Skipped, stats.Total)
	}

	t.Logf("-- modify input.zip")
	modifyFile(t, dir, "input.zip", func(old []byte) []byte {
		return createTestZip(t, map[string]string{
			"hello.txt":         "Changed hello\n",
			"subdir/nested.txt": "Changed nested\n",
			"extra.txt":         "Extra file\n",
		})
	})

	t.Logf("-- rebuild after input change")
	stats, err = runNinjaTest(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	// Both steps should run.
	if stats.Local < 2 {
		t.Errorf("expected at least 2 local steps to run, got %d", stats.Local)
	}

	// Verify new extracted content.
	buf, err := os.ReadFile(filepath.Join(dir, "out/siso/obj/extracted/hello.txt"))
	if err != nil {
		t.Fatalf("read hello.txt: %v", err)
	}
	if string(buf) != "Changed hello\n" {
		t.Errorf("hello.txt content=%q; want %q", buf, "Changed hello\n")
	}
	_, err = os.Stat(filepath.Join(dir, "out/siso/obj/extracted/extra.txt"))
	if err != nil {
		t.Errorf("stat extra.txt=%v; want nil error", err)
	}
}

func createTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	// Sort keys for deterministic output.
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f, err := w.Create(k)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Write([]byte(files[k]))
		if err != nil {
			t.Fatal(err)
		}
	}
	err := w.Close()
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
