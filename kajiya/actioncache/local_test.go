// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package actioncache

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	repb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/kajiya/blobstore"
)

// TestMigrateLegacySHA256Layout seeds an action cache in the legacy layout
// (SHA-256 results at the data dir root, flat and sharded) and checks that
// opening the cache migrates them into the keyed sha256/ root and they stay
// retrievable, with the startup validation walk enabled.
func TestMigrateLegacySHA256Layout(t *testing.T) {
	casDir := t.TempDir()
	cas, err := blobstore.NewWithOpts(t.Context(), casDir, blobstore.Options{})
	if err != nil {
		t.Fatalf("blobstore.NewWithOpts: %v", err)
	}

	// An empty ActionResult is valid and references no blobs.
	arBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(&repb.ActionResult{})
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	// Legacy flat result at the data dir root. The file name is the action's
	// digest, unrelated to the file content.
	flatD := digest.SHA256.FromBytes([]byte("flat action"))
	if err := os.WriteFile(filepath.Join(dir, flatD.Hash), arBytes, 0644); err != nil {
		t.Fatal(err)
	}
	// Legacy sharded result in a {00..ff} dir at the data dir root.
	shardD := digest.SHA256.FromBytes([]byte("sharded action"))
	if err := os.MkdirAll(filepath.Join(dir, shardD.Hash[:2]), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, shardD.Hash[:2], shardD.Hash), arBytes, 0644); err != nil {
		t.Fatal(err)
	}

	ac, err := NewWithOpts(t.Context(), dir, cas, Options{})
	if err != nil {
		t.Fatalf("NewWithOpts: %v", err)
	}

	for _, d := range []digest.Digest{flatD, shardD} {
		if _, err := ac.Get(digest.SHA256, d); err != nil {
			t.Errorf("Get(%s) after migration: %v", d, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "sha256", d.Hash)); err != nil {
			t.Errorf("result %s not at keyed path: %v", d, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, flatD.Hash)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("legacy flat result still at data dir root: %v", err)
	}
}
