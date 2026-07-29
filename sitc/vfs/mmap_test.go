// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/sitc/vfs"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestIngestedOutputIsMmappable checks that a locally produced output can be
// mapped after it has been ingested. Upper files are served with direct I/O
// so the kernel never caches their pages, and it refuses to mmap such a
// handle. Ingest therefore has to hand the content over to the CAS layer,
// which keeps the page cache. Chromium build steps map their outputs (ICU
// data files, for one), so a build fails outright when this breaks.
func TestIngestedOutputIsMmappable(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true})
	ctx := t.Context()

	content := bytes.Repeat([]byte("mapped output "), 512)
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	relPath := "obj/generated.dat"

	// An action writes the output through the mount, exactly as a build step
	// would, so it lands in the upper layer.
	if err := os.MkdirAll(filepath.Join(m.MountDir, filepath.Dir(relPath)), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.MountDir, relPath), content, 0644); err != nil {
		t.Fatalf("WriteFile through mount: %v", err)
	}

	res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{
		Path: relPath, Hash: hash, Size: int64(len(content)),
	}})
	if res[0].Err != nil || !res[0].Injected {
		t.Fatalf("RegisterFiles: err=%v injected=%t", res[0].Err, res[0].Injected)
	}
	if err := m.Store.Ingest(m.UpperDir, filepath.FromSlash(relPath), digest.Digest{Hash: hash, SizeBytes: int64(len(content))}); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(m.UpperDir, filepath.FromSlash(relPath))); !os.IsNotExist(err) {
		t.Fatalf("upper copy still present after Ingest: %v", err)
	}

	f, err := os.Open(filepath.Join(m.MountDir, relPath))
	if err != nil {
		t.Fatalf("Open through mount: %v", err)
	}
	defer f.Close()
	data, err := unix.Mmap(int(f.Fd()), 0, len(content), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		t.Fatalf("Mmap of ingested output: %v", err)
	}
	defer unix.Munmap(data)
	if !bytes.Equal(data, content) {
		t.Errorf("mapped content = %d bytes, want the written %d bytes", len(data), len(content))
	}
}
