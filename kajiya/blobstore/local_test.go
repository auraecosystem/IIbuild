// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"go.chromium.org/build/kajiya/digest"
)

// newCAS spins up a fresh CAS rooted in a per-test temp directory.
func newCAS(t *testing.T) *ContentAddressableStorage {
	t.Helper()
	cas, err := New(context.Background(), t.TempDir(), false)
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	return cas
}

func TestCAS_Delete_Idempotent(t *testing.T) {
	cas := newCAS(t)

	// Deleting a digest that was never stored is a no-op.
	if err := cas.Delete(digest.FromBlob([]byte("never stored"))); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}

	// And remains a no-op after the first call against a real blob.
	d, err := cas.Put([]byte("hello"))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := cas.Delete(d); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := cas.Delete(d); err != nil {
		t.Fatalf("Delete (second time): %v", err)
	}
}

func TestCAS_Delete_RemovesFile(t *testing.T) {
	cas := newCAS(t)
	d, err := cas.Put([]byte("delete me"))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if !cas.Has(d) {
		t.Fatal("Has returned false right after Put")
	}
	if err := cas.Delete(d); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if cas.Has(d) {
		t.Errorf("Has returned true after Delete")
	}
	if _, err := cas.Get(d); err == nil {
		t.Errorf("Get after Delete succeeded; want error")
	}
}

func TestCAS_Adopt_HappyPath(t *testing.T) {
	cas := newCAS(t)
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	payload := []byte("adoption test payload")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	d := digest.FromBlob(payload)

	if err := cas.Adopt(d, src); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("source still exists after Adopt: err=%v", err)
	}
	got, err := cas.Get(d)
	if err != nil {
		t.Fatalf("Get after Adopt: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("Get after Adopt returned wrong data")
	}
}

func TestCAS_Adopt_AlreadyPresent(t *testing.T) {
	cas := newCAS(t)
	payload := []byte("already there")
	d, err := cas.Put(payload)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Adopt with a redundant source: the CAS already has the blob, so the
	// source file should be unlinked and Adopt should succeed.
	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := cas.Adopt(d, src); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("source still exists after Adopt with already-present blob: err=%v", err)
	}
	if !cas.Has(d) {
		t.Errorf("CAS lost the blob after Adopt with already-present digest")
	}
}

// TestCAS_Adopt_Concurrent races N goroutines that all try to install the
// same digest from distinct source paths. Adopt is singleflighted by digest
// hash, so the underlying rename runs at most once per concurrent group; the
// per-caller cleanup runs unconditionally so every staging file is consumed
// (not just the winner's). This is the resumable-upload case where two
// finalizers race on the same digest from distinct upload IDs.
func TestCAS_Adopt_Concurrent(t *testing.T) {
	cas := newCAS(t)
	payload := []byte("racing payload")
	d := digest.FromBlob(payload)

	const n = 8
	tmp := t.TempDir()
	srcs := make([]string, n)
	for i := range n {
		srcs[i] = filepath.Join(tmp, "src-"+string(rune('a'+i)))
		if err := os.WriteFile(srcs[i], payload, 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}

	var wg sync.WaitGroup
	errs := make([]error, n)
	wg.Add(n)
	for i := range n {
		go func() {
			defer wg.Done()
			errs[i] = cas.Adopt(d, srcs[i])
		}()
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: Adopt: %v", i, err)
		}
	}
	if !cas.Has(d) {
		t.Errorf("CAS does not have blob after concurrent Adopt")
	}
	got, err := cas.Get(d)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("blob content corrupted by concurrent Adopt")
	}
	// Every staging file must be gone — the winner's was renamed into the
	// CAS, the losers were unlinked by Adopt's per-caller cleanup.
	for i, src := range srcs {
		if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("srcs[%d] still on disk after Adopt: err=%v", i, err)
		}
	}
}

// TestCAS_Adopt_RenameFailureLeavesSrc verifies that a failed Adopt does not
// silently consume the caller's srcPath: if the rename into the CAS fails, the
// staging file must remain on disk so the caller (or the startup sweeper) can
// recover it.
func TestCAS_Adopt_RenameFailureLeavesSrc(t *testing.T) {
	cas := newCAS(t)
	payload := []byte("rename-fail payload")
	d := digest.FromBlob(payload)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// Force Rename to fail by removing the destination shard directory.
	if err := os.RemoveAll(filepath.Dir(cas.Path(d))); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	if err := cas.Adopt(d, src); err == nil {
		t.Fatal("Adopt succeeded; want error from missing destination dir")
	}
	if _, err := os.Stat(src); err != nil {
		t.Errorf("src missing after failed Adopt: %v", err)
	}
}

func TestCAS_LinkTo_HappyPath(t *testing.T) {
	cas := newCAS(t)
	payload := []byte("link target")
	d, err := cas.Put(payload)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	dst := filepath.Join(t.TempDir(), "linked")
	if err := cas.LinkTo(d, dst); err != nil {
		t.Fatalf("LinkTo: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("linked file has wrong contents")
	}
}

// TestCAS_LinkTo_MissingBlob asserts that requesting a link for a digest that
// isn't in the CAS surfaces a *MissingBlobsError, not a raw os.PathError.
// REAPI relies on this so the gRPC layer can map the failure to NotFound.
func TestCAS_LinkTo_MissingBlob(t *testing.T) {
	cas := newCAS(t)
	missing := digest.FromBlob([]byte("never uploaded"))
	dst := filepath.Join(t.TempDir(), "link")

	err := cas.LinkTo(missing, dst)
	if err == nil {
		t.Fatalf("LinkTo on missing digest succeeded; want error")
	}
	var mbe *MissingBlobsError
	if !errors.As(err, &mbe) {
		t.Fatalf("error type = %T (%v), want *MissingBlobsError", err, err)
	}
	if len(mbe.Blobs) != 1 || mbe.Blobs[0] != missing {
		t.Errorf("MissingBlobsError.Blobs = %v, want [%v]", mbe.Blobs, missing)
	}
}
