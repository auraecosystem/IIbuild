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
