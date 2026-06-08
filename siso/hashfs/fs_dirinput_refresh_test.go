// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestExpandDirInputs_InvalidatedByRefresh verifies that Refresh drops the
// memoized directory-input expansion. Refresh exists to re-sync hashfs with the
// current on-disk truth (it resets hfs.directory and reloads state), so a
// directory input expanded and cached before the Refresh must not keep serving
// the pre-Refresh file list afterwards.
//
// Setup: directory input "d" contains only "d/a" at first expansion (cached).
// A new file "d/b" then appears on disk, and Refresh re-syncs the tree. A fresh
// expansion after Refresh must see "d/b"; were the stale dirInputCache entry to
// survive the Refresh, the cache hit would still return the pre-Refresh [d/a].
func TestExpandDirInputs_InvalidatedByRefresh(t *testing.T) {
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hfs, err := New(ctx, Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hfs.Close(ctx)
	if err := hfs.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	// Directory input "d" initially holds a single file "d/a".
	if err := os.MkdirAll(filepath.Join(root, "d"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "d", "a"), []byte("A"), 0644); err != nil {
		t.Fatal(err)
	}

	// First expansion: walks the tree and memoizes [d/a] in dirInputCache.
	first := hfs.expandDirInputs(ctx, root, []string{"d/"})
	if !slices.Contains(first, "d/a") || len(first) != 1 {
		t.Fatalf("first expansion = %v; want exactly [d/a]", first)
	}

	// A new file appears under d/ on disk, then hashfs re-syncs via Refresh.
	// Refresh resets hfs.directory and reloads state: a fresh expansion now
	// reads d/b from disk, so the re-synced truth is {d/a, d/b}.
	if err := os.WriteFile(filepath.Join(root, "d", "b"), []byte("B"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := hfs.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	// Second expansion after the re-sync must reflect the new file.
	second := hfs.expandDirInputs(ctx, root, []string{"d/"})
	if !slices.Contains(second, "d/b") {
		t.Errorf("second expansion after Refresh = %v; want it to contain d/b "+
			"(stale dirInputCache survived Refresh)", second)
	}
}
