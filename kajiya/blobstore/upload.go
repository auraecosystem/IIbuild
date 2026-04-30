// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"

	"go.chromium.org/build/kajiya/digest"
)

// DigestMismatchError represents an error where the actual digest differs from the expected digest during verification.
type DigestMismatchError struct {
	Actual   digest.Digest
	Expected digest.Digest
}

// Error returns a human-readable error message.
func (e *DigestMismatchError) Error() string {
	return fmt.Sprintf("hash mismatch: got %s, want %s", e.Actual, e.Expected)
}

// UploadTooLargeError represents an error where the uploaded blob is larger than the expected size.
type UploadTooLargeError struct {
	Actual   int64
	Expected int64
}

// Error returns a human-readable error message.
func (e *UploadTooLargeError) Error() string {
	return fmt.Sprintf("upload too large: got %d bytes, want %d bytes", e.Actual, e.Expected)
}

// ErrBlobExists is returned by NewUploadWriter / OpenUploadWriter if the CAS already contains the expected digest.
var ErrBlobExists = errors.New("blob already exists")

// UploadWriter streams the on-wire bytes of a single ByteStream.Write call
// (across one or many resumed sessions) into a staging file under
// {cas.tmpDir}/{uploadID}, and finalises the upload on Close():
//
//   - For IDENTITY uploads, the staging file IS the final blob: Close()
//     verifies the hash by streaming the file through SHA-256 and Adopts
//     it into the CAS.
//   - For ZSTD uploads, the staging file holds the raw on-wire compressed
//     bytes; Close() streams it through a zstd decoder, hashes the
//     decompressed output into a sibling temp file, and Adopts the
//     decompressed file. Storing the on-wire bytes (rather than
//     decoding-on-the-fly) is what lets a client resume an upload at
//     a compressed-stream byte offset.
//
// Callers (typically Service.Write) own the partial-upload bookkeeping
// that decides whether to keep the staging file across stream breaks
// (so a future Write can resume) or discard it.
type UploadWriter struct {
	expectedDigest digest.Digest
	uploadID       uuid.UUID
	compressor     repb.Compressor_Value

	cas  *ContentAddressableStorage
	file *os.File
	path string
	size int64 // on-wire bytes accumulated in the staging file
}

// NewUploadWriter starts a fresh upload. Fails with ErrBlobExists if the CAS
// already contains the expected digest, and with fs.ErrExist if a staging
// file for this uploadID already exists.
func (c *ContentAddressableStorage) NewUploadWriter(d digest.Digest, uploadID uuid.UUID, compressor repb.Compressor_Value) (*UploadWriter, error) {
	if c.Has(d) {
		return nil, ErrBlobExists
	}

	path := filepath.Join(c.tmpDir, uploadID.String())
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return nil, err
	}

	return &UploadWriter{
		expectedDigest: d,
		uploadID:       uploadID,
		compressor:     compressor,
		cas:            c,
		file:           f,
		path:           path,
	}, nil
}

// OpenUploadWriter reopens an existing staging file for append, for use
// when a client resumes a previously-interrupted upload via a fresh
// ByteStream.Write stream with write_offset > 0. The returned writer's
// internal size is set to currentSize, which the caller must have
// validated against the resource name and on-disk file size.
func (c *ContentAddressableStorage) OpenUploadWriter(d digest.Digest, uploadID uuid.UUID, compressor repb.Compressor_Value, currentSize int64) (*UploadWriter, error) {
	if c.Has(d) {
		return nil, ErrBlobExists
	}

	path := filepath.Join(c.tmpDir, uploadID.String())
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if fi.Size() != currentSize {
		_ = f.Close()
		return nil, fmt.Errorf("staging file size %d does not match expected offset %d", fi.Size(), currentSize)
	}

	return &UploadWriter{
		expectedDigest: d,
		uploadID:       uploadID,
		compressor:     compressor,
		cas:            c,
		file:           f,
		path:           path,
		size:           currentSize,
	}, nil
}

// Truncate resets the staging file to zero length and rewinds the writer
// to offset zero. Used when a client opens a fresh Write stream with
// write_offset == 0 against an uploadID that already has partial data.
func (uw *UploadWriter) Truncate() error {
	if uw.file == nil {
		return fs.ErrInvalid
	}
	if err := uw.file.Truncate(0); err != nil {
		return err
	}
	if _, err := uw.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	uw.size = 0
	return nil
}

// Size returns the on-wire bytes appended so far. Equal to the staging
// file's current size on disk.
func (uw *UploadWriter) Size() int64 { return uw.size }

// Write appends p to the staging file. For IDENTITY uploads, also enforces
// the expected size up-front so a too-large client can be rejected without
// finalising the digest. For ZSTD uploads the on-wire size is unrelated to
// the digest's expected size, so the size guard is skipped — Close() does
// the final size + hash check.
func (uw *UploadWriter) Write(p []byte) (n int, err error) {
	if uw.file == nil {
		return 0, fs.ErrInvalid
	}
	// Note: failures here do NOT delete the staging file. The caller
	// (Service.Write) decides whether to keep it for a future resume or
	// to call Discard().
	if uw.cas.Has(uw.expectedDigest) {
		return 0, ErrBlobExists
	}

	n, err = uw.file.Write(p)
	if n > 0 {
		uw.size += int64(n)
	}
	if err == nil && uw.compressor == repb.Compressor_IDENTITY && uw.size > uw.expectedDigest.Size {
		err = &UploadTooLargeError{Actual: uw.size, Expected: uw.expectedDigest.Size}
	}
	return n, err
}

// Pause closes the underlying file handle but leaves the staging file on
// disk so that a future OpenUploadWriter can reopen it. Returns the bytes
// accumulated so far.
func (uw *UploadWriter) Pause() (int64, error) {
	if uw.file == nil {
		return uw.size, nil
	}
	err := uw.file.Close()
	uw.file = nil
	return uw.size, err
}

// Discard closes the writer and removes the staging file. Used when a
// client gives up on the upload (or the sweeper evicts an idle one).
func (uw *UploadWriter) Discard() error {
	var firstErr error
	if uw.file != nil {
		if err := uw.file.Close(); err != nil {
			firstErr = err
		}
		uw.file = nil
	}
	if err := os.Remove(uw.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		if firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Close finalises the upload. It hashes the staging file (decompressing
// for ZSTD), verifies the hash matches the expected digest, and Adopts
// the final blob into the CAS. The staging file is removed on every
// path — success and failure alike — so callers don't need to clean up.
func (uw *UploadWriter) Close() (err error) {
	if uw.file == nil {
		return fs.ErrInvalid
	}
	if err := uw.file.Close(); err != nil {
		return err
	}
	uw.file = nil

	// On any failure, remove the staging file so we don't leave dead
	// data behind. Adopt() on success consumes the staging file by
	// renaming it; only the failure path needs an explicit Remove.
	defer func() {
		if err != nil {
			if e := os.Remove(uw.path); e != nil && !errors.Is(e, fs.ErrNotExist) {
				slog.Warn("failed to remove staging file", "path", uw.path, "error", e)
			}
		}
	}()

	if uw.compressor == repb.Compressor_IDENTITY {
		return uw.finalizeIdentity()
	}
	return uw.finalizeZstd()
}

// finalizeIdentity hashes the staging file and Adopts it directly into the
// CAS — no second copy needed because the staging bytes already are the
// final blob bytes.
func (uw *UploadWriter) finalizeIdentity() error {
	src, err := os.Open(uw.path)
	if err != nil {
		return err
	}
	hasher := digest.HashFn.New()
	if _, err := io.Copy(hasher, src); err != nil {
		_ = src.Close()
		return err
	}
	if err := src.Close(); err != nil {
		return err
	}
	actual := digest.Digest{
		Hash: hex.EncodeToString(hasher.Sum(nil)),
		Size: uw.size,
	}
	if actual != uw.expectedDigest {
		return &DigestMismatchError{Actual: actual, Expected: uw.expectedDigest}
	}
	return uw.cas.Adopt(uw.expectedDigest, uw.path)
}

// finalizeZstd streams the staging file through a zstd decoder into a
// sibling temp file (hashing as it goes), verifies the digest, and Adopts
// the decompressed file into the CAS. The compressed staging file is
// removed once Adopt succeeds.
func (uw *UploadWriter) finalizeZstd() (err error) {
	src, err := os.Open(uw.path)
	if err != nil {
		return err
	}
	defer src.Close()

	decoder, err := zstd.NewReader(src)
	if err != nil {
		return err
	}
	defer decoder.Close()

	decPath := uw.path + ".dec"
	decF, err := os.OpenFile(decPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	// Remove the decompressed temp on any error path. Adopt() on success
	// renames it away, after which Remove is a no-op (handled below).
	defer func() {
		if err != nil {
			if e := os.Remove(decPath); e != nil && !errors.Is(e, fs.ErrNotExist) {
				slog.Warn("failed to remove decompressed staging file", "path", decPath, "error", e)
			}
		}
	}()

	hasher := digest.HashFn.New()
	mw := io.MultiWriter(decF, hasher)
	decSize, err := io.Copy(mw, decoder)
	if cerr := decF.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}

	actual := digest.Digest{
		Hash: hex.EncodeToString(hasher.Sum(nil)),
		Size: decSize,
	}
	if actual != uw.expectedDigest {
		return &DigestMismatchError{Actual: actual, Expected: uw.expectedDigest}
	}
	if err := uw.cas.Adopt(uw.expectedDigest, decPath); err != nil {
		return err
	}
	// Adopt of decPath succeeded; the compressed staging file is no
	// longer needed.
	if e := os.Remove(uw.path); e != nil && !errors.Is(e, fs.ErrNotExist) {
		slog.Warn("failed to remove compressed staging file", "path", uw.path, "error", e)
	}
	return nil
}
