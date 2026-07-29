// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"go.chromium.org/build/sitc/cas"
)

// TestFetchFromCASPropagatesError checks that a CAS miss never serves a local
// file, not even one whose content matches the registered digest. A digest-
// backed node must serve the CAS blob, so a fetch failure becomes an error
// rather than a same-size local read that could be stale.
func TestFetchFromCASPropagatesError(t *testing.T) {
	content := []byte("fresh-content!")
	sum := sha256.Sum256(content)
	dig := hex.EncodeToString(sum[:])

	lowerDir := t.TempDir()
	relPath := "sub/out.txt"
	if err := os.MkdirAll(filepath.Join(lowerDir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	// A byte-identical local file must still not be served on a CAS miss.
	if err := os.WriteFile(filepath.Join(lowerDir, relPath), content, 0644); err != nil {
		t.Fatal(err)
	}

	// A store with a nil client fails every remote fetch.
	store := cas.NewStore(t.TempDir(), "", nil, nil)
	v := New(Config{LocalLower: lowerDir, CAS: store})
	node := v.newFileNode(relPath, v.attrNow(syscall.S_IFREG|0644, uint64(len(content)), 1), dig, int64(len(content)), true)

	if p, err := node.fetchFromCAS(t.Context(), dig, int64(len(content))); err == nil {
		t.Errorf("fetchFromCAS served local path %q on a CAS miss, want error", p)
	}
}
