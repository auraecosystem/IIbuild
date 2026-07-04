// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.chromium.org/build/siso/path"
)

// TestState_SourceEntries pins mtime-only source persistence: a statted-but-
// unread file saves as a source entry (plus a missing_digests name for old
// readers), reloads clean and still digestless, and any disk change dirties it.
func TestState_SourceEntries(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(dir, ".siso_fs_state")
	src := filepath.Join(dir, "tool.py")
	if err := os.WriteFile(src, []byte("print('hi')"), 0755); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Second)
	if err := os.Chtimes(src, past, past); err != nil {
		t.Fatal(err)
	}
	targets := []string{"all"}

	// buildSession tracks the file by mtime only (StatMtime queues no digest)
	// and saves. The state file is removed first: a clean load skips the save
	// (shouldSkipSave), so each case starts from a freshly written state.
	buildSession := func() {
		t.Helper()
		if err := os.Remove(stateFile); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		hfs, err := New(ctx, Option{StateFile: stateFile})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hfs.StatMtime(ctx, dir, "tool.py"); err != nil {
			t.Fatal(err)
		}
		hfs.SetBuildTargets(ctx, targets, true)
		if err := hfs.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	buildSession()

	st, err := Load(ctx, Option{StateFile: stateFile})
	if err != nil {
		t.Fatal(err)
	}
	var sourceNames []string
	for _, ent := range st.SourceEntries {
		sourceNames = append(sourceNames, ent.Name)
		if ent.Id.ModTime != past.UnixNano() {
			t.Errorf("source entry %s mod_time = %d; want %d", ent.Name, ent.Id.ModTime, past.UnixNano())
		}
	}
	if !slices.Contains(sourceNames, src) {
		t.Fatalf("source_entries = %q; want it to contain %q", sourceNames, src)
	}
	// Old readers stay conservative: the name is still in missing_digests.
	if !slices.Contains(st.MissingDigests, src) {
		t.Errorf("missing_digests = %d names without %q; want it listed for old readers", len(st.MissingDigests), src)
	}

	// Unchanged disk: reload is clean (fast no-op), source tracked and still digestless.
	func() {
		hfs, err := New(ctx, Option{StateFile: stateFile})
		if err != nil {
			t.Fatal(err)
		}
		defer hfs.Close(ctx)
		if err := hfs.WaitReady(ctx); err != nil {
			t.Fatal(err)
		}
		if !hfs.IsClean(targets) {
			t.Errorf("IsClean = false after unchanged reload; want true (fast no-op)")
		}
		e, _, _, ok := hfs.directory.lookup(ctx, path.FromClean(src))
		if !ok || e == nil {
			t.Fatalf("source %q not tracked after reload (ok=%v)", src, ok)
		}
		if mtime := e.getMtime(); !mtime.Equal(past) {
			t.Errorf("reloaded mtime = %v; want %v", mtime, past)
		}
		if d := e.digest(); !d.IsZero() {
			t.Errorf("reloaded source has digest %v; want none (lazy)", d)
		}
	}()

	// Touched file: reload must be dirty. Each case restarts from a fresh state.
	buildSession()
	newer := time.Now().Add(-1 * time.Second)
	if err := os.Chtimes(src, newer, newer); err != nil {
		t.Fatal(err)
	}
	func() {
		hfs, err := New(ctx, Option{StateFile: stateFile})
		if err != nil {
			t.Fatal(err)
		}
		defer hfs.Close(ctx)
		if err := hfs.WaitReady(ctx); err != nil {
			t.Fatal(err)
		}
		if hfs.IsClean(targets) {
			t.Errorf("IsClean = true after touching %q; want false", src)
		}
	}()

	// Removed file: reload must be dirty.
	if err := os.Chtimes(src, past, past); err != nil {
		t.Fatal(err)
	}
	buildSession()
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	func() {
		hfs, err := New(ctx, Option{StateFile: stateFile})
		if err != nil {
			t.Fatal(err)
		}
		defer hfs.Close(ctx)
		if err := hfs.WaitReady(ctx); err != nil {
			t.Fatal(err)
		}
		if hfs.IsClean(targets) {
			t.Errorf("IsClean = true after removing %q; want false", src)
		}
	}()
}

// TestState_SourceEntries_OldStateStaysConservative: an old-writer state
// (missing_digests, no source_entries) still reloads dirty via the eager path.
func TestState_SourceEntries_OldStateStaysConservative(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(dir, ".siso_fs_state")
	src := filepath.Join(dir, "gen.h")
	if err := os.WriteFile(src, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	targets := []string{"all"}

	// Simulate an old writer: strip source_entries from a saved state.
	func() {
		hfs, err := New(ctx, Option{StateFile: stateFile})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hfs.StatMtime(ctx, dir, "gen.h"); err != nil {
			t.Fatal(err)
		}
		hfs.SetBuildTargets(ctx, targets, true)
		if err := hfs.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	st, err := Load(ctx, Option{StateFile: stateFile})
	if err != nil {
		t.Fatal(err)
	}
	st.SourceEntries = nil
	if err := Save(ctx, st, Option{StateFile: stateFile}); err != nil {
		t.Fatal(err)
	}

	hfs, err := New(ctx, Option{StateFile: stateFile})
	if err != nil {
		t.Fatal(err)
	}
	defer hfs.Close(ctx)
	if err := hfs.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	if hfs.IsClean(targets) {
		t.Errorf("IsClean = true for an old-format state with missing digests; want false (conservative)")
	}
}
