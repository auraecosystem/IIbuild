// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package cas implements Content-Addressable Storage operations for scanning,
// digesting, and uploading files to an REAPI backend.
package cas

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"syscall"
)

// DigestedFile represents a file that has been hashed and is ready for upload.
type DigestedFile struct {
	Path   string
	Size   int64
	Digest string
}

// digestFile computes the SHA-256 digest of a single file using the provided buffer.
func digestFile(path string, buf []byte) (DigestedFile, error) {
	fd, err := os.Open(path)
	if err != nil {
		return DigestedFile{}, err
	}

	hasher := sha256.New()
	size, err := io.CopyBuffer(hasher, fd, buf)
	closeErr := fd.Close()
	if err != nil {
		return DigestedFile{}, err
	}
	if closeErr != nil {
		return DigestedFile{}, closeErr
	}

	return DigestedFile{
		Path:   path,
		Size:   size,
		Digest: hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}

// hashWorker is a persistent worker that reads from c.hashCh and hashes files.
func hashWorker(c *Client) {
	defer c.wg.Done()
	buf := make([]byte, c.opts.HashChunkSize)
	for job := range c.hashCh {
		df, err := digestFile(job.path, buf)
		if err != nil {
			if os.IsNotExist(err) {
				slog.Debug("skipped file", "path", job.path, "reason", err)
				job.wg.Done()
				continue
			}
			if errors.Is(err, syscall.EISDIR) {
				job.wg.Done()
				continue
			}
			slog.Error("failed to digest file", "path", job.path, "reason", err)
			select {
			case job.errc <- err:
			default:
			}
			job.wg.Done()
			continue
		}
		select {
		case job.out <- df:
		case <-job.ctx.Done():
		}
		job.wg.Done()
	}
}
