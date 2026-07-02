// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"go.chromium.org/build/hashigo/digest"
)

// EnsureLayout creates the necessary directory structure for a hash-addressed
// storage. Existing blobs (file names of exactly hexLen hex chars) are migrated
// without data loss. Returns the number of blobs moved during migration (if any).
func EnsureLayout(dataDir string, sharded bool, hexLen int) (moved int, err error) {
	var layout string
	if sharded {
		moved, err = ensureSharded(dataDir, hexLen)
		layout = "sharded"
	} else {
		moved, err = ensureFlat(dataDir, hexLen)
		layout = "flat"
	}
	if err != nil {
		return moved, err
	}
	if moved > 0 {
		slog.Info("migrated data layout", "path", dataDir, "moved_blobs", moved, "target_layout", layout)
	}
	return moved, nil
}

// ensureSharded creates {00..ff} shard directories and moves any top-level
// blob files into their corresponding shard.
func ensureSharded(dataDir string, hexLen int) (int, error) {
	var moved int

	// Create subdirectories {00, 01, ..., ff} for sharding by hash prefix.
	for i := range 256 {
		err := os.Mkdir(filepath.Join(dataDir, fmt.Sprintf("%02x", i)), 0755)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return moved, err
		}
	}

	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !looksLikeBlobName(name, hexLen) {
			continue
		}

		src := filepath.Join(dataDir, name)
		dst := filepath.Join(dataDir, name[:2], name)
		if err := os.Rename(src, dst); err != nil {
			return moved, err
		}
		moved++
	}

	return moved, nil
}

// ensureFlat moves blobs out of any existing shard directories up into dataDir
// and removes the now-empty shard dirs.
func ensureFlat(dataDir string, hexLen int) (int, error) {
	var moved int

	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !looksLikeShardDir(name) {
			continue
		}

		shardDir := filepath.Join(dataDir, name)
		blobs, err := os.ReadDir(shardDir)
		if err != nil {
			return moved, err
		}

		for _, b := range blobs {
			if b.IsDir() || !looksLikeBlobName(b.Name(), hexLen) {
				continue
			}
			src := filepath.Join(shardDir, b.Name())
			dst := filepath.Join(dataDir, b.Name())
			if err := os.Rename(src, dst); err != nil {
				return moved, err
			}
			moved++
		}

		// Best-effort cleanup of the now-empty shard dir; non-empty
		// (unexpected contents) is left for validate() to flag.
		_ = os.Remove(shardDir)
	}

	return moved, nil
}

// MigrateLegacySHA256 moves SHA-256 entries from the legacy layout, which
// stored them at the data dir root (flat, or in {00..ff} shard directories),
// into the keyed subdirectory fnRoot. Only entries that belong to the legacy
// layout are touched: blob files of exactly hexLen hex chars and two-hex-char
// shard directories (function subdirectories and the tmp dir have longer
// names). Shard directories are renamed wholesale when possible, falling back
// to per-blob moves into an existing target (e.g. after an interrupted
// migration). The flat/sharded layout inside fnRoot is normalized by the
// EnsureLayout call that follows. Returns the number of top-level entries
// relocated.
func MigrateLegacySHA256(dataDir, fnRoot string, hexLen int) (moved int, err error) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case !e.IsDir() && looksLikeBlobName(name, hexLen):
			if err := os.Rename(filepath.Join(dataDir, name), filepath.Join(fnRoot, name)); err != nil {
				return moved, err
			}
			moved++
		case e.IsDir() && looksLikeShardDir(name):
			if err := moveShardDir(filepath.Join(dataDir, name), filepath.Join(fnRoot, name), hexLen); err != nil {
				return moved, err
			}
			moved++
		}
	}
	if moved > 0 {
		slog.Info("migrated legacy sha256 entries into keyed directory", "path", fnRoot, "moved_entries", moved)
	}
	return moved, nil
}

// moveShardDir moves a legacy shard directory into the keyed root: a whole-
// directory rename when the target does not exist yet, otherwise blob-by-blob
// into the existing target directory.
func moveShardDir(src, dst string, hexLen int) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	blobs, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, b := range blobs {
		if b.IsDir() || !looksLikeBlobName(b.Name(), hexLen) {
			continue
		}
		// A blob already present at the destination is replaced; content is
		// identical by content-addressing.
		if err := os.Rename(filepath.Join(src, b.Name()), filepath.Join(dst, b.Name())); err != nil {
			return err
		}
	}
	// Best-effort cleanup of the now-empty shard dir; non-empty (unexpected
	// contents) is left for validate() to flag.
	_ = os.Remove(src)
	return nil
}

func looksLikeShardDir(name string) bool {
	return len(name) == 2 && digest.IsHex(name[0]) && digest.IsHex(name[1])
}

func looksLikeBlobName(name string, hexLen int) bool {
	if len(name) != hexLen {
		return false
	}
	for i := range len(name) {
		if !digest.IsHex(name[i]) {
			return false
		}
	}
	return true
}
