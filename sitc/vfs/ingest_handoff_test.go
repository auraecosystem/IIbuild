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

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/sitc/cas"
)

// TestOpenFallsBackToCASAfterIngest covers the handoff between an ingest and
// a concurrent reader: Open picks the upper copy, Ingest publishes the blob
// and removes that copy, and the physical open then fails with ENOENT. The
// blob exists by that point, so the read must complete from the CAS instead
// of failing.
func TestOpenFallsBackToCASAfterIngest(t *testing.T) {
	upper := t.TempDir()
	store := cas.NewStore(t.TempDir(), "", nil, nil)
	content := []byte("output produced by a local action")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	relPath := "out.o"
	if err := os.WriteFile(filepath.Join(upper, relPath), content, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	v := New(Config{UpperDir: upper, CAS: store})
	node := v.newFileNode(relPath, v.attrNow(syscall.S_IFREG|0644, uint64(len(content)), 1), hash, int64(len(content)), true)

	// Run the ingest exactly where the reader is most exposed: after Open
	// has committed to the upper path, before it opens it.
	var ingestErr error
	var ingested bool
	v.afterUpperSelect = func() {
		if ingested {
			return
		}
		ingested = true
		ingestErr = store.Ingest(upper, relPath, digest.Digest{Hash: hash, SizeBytes: int64(len(content))})
	}

	fh, _, errno := node.Open(t.Context(), syscall.O_RDONLY)
	if ingestErr != nil {
		t.Fatalf("Ingest during open: %v", ingestErr)
	}
	if errno != 0 {
		t.Fatalf("Open after the upper copy was ingested = errno %v, want success", errno)
	}
	if _, err := os.Lstat(filepath.Join(upper, relPath)); !os.IsNotExist(err) {
		t.Fatalf("upper copy still present, the handoff was never exercised: %v", err)
	}

	reader, ok := fh.(*VirtualFileHandle)
	if !ok {
		t.Fatalf("Open returned %T, want *VirtualFileHandle", fh)
	}
	defer reader.Release(t.Context())
	got := make([]byte, len(content))
	res, rerrno := reader.Read(t.Context(), got, 0)
	if rerrno != 0 {
		t.Fatalf("Read = errno %v", rerrno)
	}
	bs, status := res.Bytes(got)
	if !status.Ok() {
		t.Fatalf("Read result Bytes = %v", status)
	}
	if string(bs) != string(content) {
		t.Errorf("content after handoff = %q, want %q", bs, content)
	}
}
