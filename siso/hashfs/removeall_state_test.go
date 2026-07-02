// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/path"
)

// TestState_RemoveAllFailureKeepsEntry verifies a failed disk removal keeps
// the generated file's hashfs entry, so the file stays in saved state.
// CleanDead leaves an undeletable dead output behind (warn-and-continue); if
// RemoveAll replaced the entry with an error entry, State would drop the path,
// it would vanish from PreviouslyGeneratedFiles, and clean-dead would never
// retry the removal in later builds.
func TestState_RemoveAllFailureKeepsEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permission bits do not block removal on windows")
	}
	if os.Getuid() == 0 {
		t.Skip("running as root; permission bits are not enforced")
	}
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	hfs, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hfs.Close(ctx)
	if err := hfs.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	cmdhash := []byte("dummy-cmdhash")
	if err := hfs.WriteFile(ctx, dir, "gen/dead", []byte("dead"), false, time.Now(), cmdhash, nil); err != nil {
		t.Fatalf("WriteFile=%v", err)
	}
	if err := hfs.Flush(ctx, dir, []path.Path{"gen/dead"}); err != nil {
		t.Fatalf("Flush=%v", err)
	}

	// Strip write permission from the parent so unlinking gen/dead fails,
	// like a sharing violation or permission error during clean-dead.
	genDir := filepath.Join(dir, "gen")
	if err := os.Chmod(genDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(genDir, 0o755); err != nil {
			t.Error(err)
		}
	})

	if err := hfs.RemoveAll(ctx, dir, "gen/dead"); err == nil {
		t.Fatal("RemoveAll=nil; want error (test setup failed to block the removal)")
	}
	if _, err := os.Lstat(filepath.Join(dir, "gen/dead")); err != nil {
		t.Fatalf("Lstat(gen/dead)=%v; want file left on disk", err)
	}

	m := hashfs.StateMap(hfs.State(ctx))
	ent, ok := m[filepath.ToSlash(filepath.Join(dir, "gen/dead"))]
	if !ok {
		t.Fatal("gen/dead missing from state after failed RemoveAll; clean-dead will never retry removing it")
	}
	if !bytes.Equal(ent.CmdHash, cmdhash) {
		t.Errorf("gen/dead cmdhash = %q; want %q so it stays in PreviouslyGeneratedFiles", ent.CmdHash, cmdhash)
	}
}
