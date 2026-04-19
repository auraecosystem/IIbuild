// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package osfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestFileDigestFromXattr_AutoDisable verifies that consecutive probe
// failures disable the xattr digest feature for the rest of the OSFS
// lifetime, so that filesystems without the configured digest xattr
// (e.g. a plain ext4 dev workstation) stop paying per-call lgetxattr.
func TestFileDigestFromXattr_AutoDisable(t *testing.T) {
	ctx := context.Background()
	// Use a name unlikely to ever be set on a temp file; the point
	// is to exercise the failure path regardless of whether the
	// underlying filesystem supports xattrs (we treat ENODATA and
	// ENOTSUP identically).
	ofs := New(ctx, "test", Option{DigestXattrName: "user.siso.test.absent"})

	dir := t.TempDir()
	fname := filepath.Join(dir, "f")
	if err := os.WriteFile(fname, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Up to (threshold - 1) consecutive failures must not disable.
	for i := 0; i < xattrDisableThreshold-1; i++ {
		_, err := ofs.FileDigestFromXattr(ctx, fname, 5)
		if err == nil {
			t.Fatalf("probe %d: unexpectedly succeeded; test assumes xattr is absent", i)
		}
		if errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("probe %d: prematurely disabled (returned ErrUnsupported)", i)
		}
	}
	if ofs.xattrDisabled.Load() {
		t.Fatalf("disabled after only %d failures; want >= %d", xattrDisableThreshold-1, xattrDisableThreshold)
	}

	// The threshold-th failure should flip the disabled flag; still a
	// real syscall error returned for this call.
	_, err := ofs.FileDigestFromXattr(ctx, fname, 5)
	if err == nil {
		t.Fatal("threshold probe unexpectedly succeeded")
	}
	if !ofs.xattrDisabled.Load() {
		t.Fatalf("should be disabled after %d failures", xattrDisableThreshold)
	}

	// Subsequent probes must short-circuit to ErrUnsupported without
	// issuing a syscall. We can't observe "no syscall" directly here,
	// but we can observe the sentinel return value.
	_, err = ofs.FileDigestFromXattr(ctx, fname, 5)
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("after disable: got err=%v; want ErrUnsupported", err)
	}
}

func TestMmapDigest(t *testing.T) {
	ctx := context.Background()
	ofs := New(ctx, "test", Option{})
	dir := t.TempDir()

	t.Run("small_file_falls_back", func(t *testing.T) {
		fname := filepath.Join(dir, "small")
		body := bytes.Repeat([]byte("x"), 1024)
		if err := os.WriteFile(fname, body, 0o644); err != nil {
			t.Fatal(err)
		}
		fsc := ofs.FileSource(fname, int64(len(body)))
		_, err := fsc.MmapDigest(ctx)
		if !errors.Is(err, errMmapTooSmall) {
			t.Fatalf("small file: got err=%v; want errMmapTooSmall", err)
		}
	})

	t.Run("large_file_matches_sha256", func(t *testing.T) {
		fname := filepath.Join(dir, "large")
		body := bytes.Repeat([]byte("abcdefgh"), mmapDigestThreshold/8+128)
		if err := os.WriteFile(fname, body, 0o644); err != nil {
			t.Fatal(err)
		}
		fsc := ofs.FileSource(fname, int64(len(body)))
		got, err := fsc.MmapDigest(ctx)
		if err != nil {
			t.Fatalf("MmapDigest: %v", err)
		}
		want := sha256.Sum256(body)
		if got.Hash != hex.EncodeToString(want[:]) {
			t.Fatalf("hash mismatch: got %s, want %s", got.Hash, hex.EncodeToString(want[:]))
		}
		if got.SizeBytes != int64(len(body)) {
			t.Fatalf("size mismatch: got %d, want %d", got.SizeBytes, len(body))
		}
	})

	t.Run("missing_file", func(t *testing.T) {
		fsc := ofs.FileSource(filepath.Join(dir, "nope"), -1)
		_, err := fsc.MmapDigest(ctx)
		if err == nil {
			t.Fatal("missing file: expected error, got nil")
		}
		if errors.Is(err, errMmapTooSmall) {
			t.Fatalf("missing file: got errMmapTooSmall, want open error: %v", err)
		}
	})
}
