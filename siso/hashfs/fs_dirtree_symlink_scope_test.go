// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"os"
	"path/filepath"
	"testing"
)

// freshDigestHashFS builds a ready HashFS with no cached digests, so a second
// measurement on the same workspace is not masked by what an earlier call cached.
func freshDigestHashFS(t *testing.T) *HashFS {
	t.Helper()
	ctx := t.Context()
	hfs, err := New(ctx, Option{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hfs.Close(ctx) })
	if err := hfs.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	return hfs
}

// TestDirTreeDigest_SymlinkScopedToDir asserts a digested directory's tree
// digest depends only on what lives inside that directory, not the workspace root.
//
// Special case: a symlink in gen/ pointing at ../shared/data resolves inside
// root yet OUTSIDE gen/. That target is not part of gen/'s tree, so editing it
// must NOT change gen/'s digest; the locality boundary is root/gen, not root.
func TestDirTreeDigest_SymlinkScopedToDir(t *testing.T) {
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// shared/data lives inside root but OUTSIDE gen/.
	sharedDir := filepath.Join(root, "shared")
	if err := os.MkdirAll(sharedDir, 0755); err != nil {
		t.Fatal(err)
	}
	sharedData := filepath.Join(sharedDir, "data")
	if err := os.WriteFile(sharedData, []byte("X"), 0644); err != nil {
		t.Fatal(err)
	}

	// gen/ contains a real file plus a symlink that escapes gen/ but stays
	// within root: gen/link -> ../shared/data resolves to <root>/shared/data.
	genDir := filepath.Join(root, "gen")
	if err := os.MkdirAll(genDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(genDir, "keep"), []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "shared", "data"), filepath.Join(genDir, "link")); err != nil {
		t.Fatal(err)
	}

	hfs1 := freshDigestHashFS(t)
	digest1, err := hfs1.DigestFromDisk(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DigestFromDisk(gen) #1: %v", err)
	}

	// Change shared/data (outside gen/). Different length and content so any
	// content-hashing of the symlink target would be observable in the digest.
	if err := os.WriteFile(sharedData, []byte("YYYY"), 0644); err != nil {
		t.Fatal(err)
	}

	hfs2 := freshDigestHashFS(t)
	digest2, err := hfs2.DigestFromDisk(ctx, root, "gen")
	if err != nil {
		t.Fatalf("DigestFromDisk(gen) #2: %v", err)
	}

	if digest1 != digest2 {
		t.Errorf("gen/ tree digest changed when a file OUTSIDE gen/ (shared/data) was edited: %s -> %s; gen/'s digest must not depend on content outside gen/ (locality boundary should be root/gen, not root)", digest1, digest2)
	}
}
