// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/sitc/vfs"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestRenameDigestBackedShadowsStaleLower checks that renaming a registered
// (CAS-backed) file whose name also has a stale local-lower copy materializes
// the registered CAS content, not the stale lower bytes. This is the union
// precedence bug: materialization must follow the node's provenance, not the
// layer scan order.
func TestRenameDigestBackedShadowsStaleLower(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true})

	// Stale copy in the local lower layer at the same path.
	if err := os.WriteFile(filepath.Join(m.LowerDir, "out.o"), []byte("STALE LOWER BYTES"), 0644); err != nil {
		t.Fatalf("WriteFile lower: %v", err)
	}

	// Fresh registered content lives in the CAS (mock).
	fresh := []byte("FRESH REGISTERED CAS CONTENT")
	sum := sha256.Sum256(fresh)
	hash := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(m.MockDir, hash), fresh, 0644); err != nil {
		t.Fatalf("WriteFile mock: %v", err)
	}

	res := m.VFS.RegisterFiles(t.Context(), []vfs.FileRegistration{{
		Path: "out.o", Hash: hash, Size: int64(len(fresh)),
	}})
	if res[0].Err != nil {
		t.Fatalf("RegisterFiles: %v", res[0].Err)
	}
	if !res[0].Injected {
		t.Fatalf("RegisterFiles did not inject the registered file")
	}

	src := filepath.Join(m.MountDir, "out.o")
	dst := filepath.Join(m.MountDir, "moved.o")
	if err := os.Rename(src, dst); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("ReadFile(dst): %v", err)
	}
	if string(got) != string(fresh) {
		t.Errorf("renamed content = %q, want registered CAS content %q", got, fresh)
	}
}

// TestRenameDigestBackedCASAbsentFails checks that renaming a registered
// file whose blob is not available fails and does not fall back to
// materializing a same-name stale lower copy.
func TestRenameDigestBackedCASAbsentFails(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true})

	stale := []byte("STALE LOWER BYTES")
	if err := os.WriteFile(filepath.Join(m.LowerDir, "out.o"), stale, 0644); err != nil {
		t.Fatalf("WriteFile lower: %v", err)
	}

	// Register a digest whose blob is in neither the mock nor a remote CAS.
	missing := []byte("content that was never uploaded")
	sum := sha256.Sum256(missing)
	hash := hex.EncodeToString(sum[:])

	res := m.VFS.RegisterFiles(t.Context(), []vfs.FileRegistration{{
		Path: "out.o", Hash: hash, Size: int64(len(missing)),
	}})
	if res[0].Err != nil {
		t.Fatalf("RegisterFiles: %v", res[0].Err)
	}

	src := filepath.Join(m.MountDir, "out.o")
	dst := filepath.Join(m.MountDir, "moved.o")
	if err := os.Rename(src, dst); err == nil {
		t.Fatalf("Rename succeeded, want failure on absent CAS blob")
	}
	// Nothing must have been materialized at the destination, and in
	// particular not the stale lower bytes.
	if _, err := os.Lstat(filepath.Join(m.UpperDir, "moved.o")); !os.IsNotExist(err) {
		t.Errorf("upper dst exists after failed rename: %v (stale bytes must not be materialized)", err)
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Errorf("dst visible after failed rename: %v", err)
	}
}
