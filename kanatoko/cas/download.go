// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"google.golang.org/genproto/googleapis/bytestream"
)

// ErrIncompleteDownload is returned when the downloaded size does not match
// the expected file size.
var ErrIncompleteDownload = errors.New("download incomplete")

// ErrDigestMismatch is returned when the SHA-256 digest of the downloaded
// content does not match the expected digest.
var ErrDigestMismatch = errors.New("downloaded content digest does not match expected digest")

func downloadFile(ctx context.Context, client bytestream.ByteStreamClient, f DigestedFile) error {
	if f.Size == 0 {
		// Create an empty file.
		if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
			slog.ErrorContext(ctx, "failed to create directory", "path", f.Path, "reason", err)
			return err
		}
		fd, err := os.Create(f.Path)
		if err != nil {
			slog.ErrorContext(ctx, "failed to create file", "path", f.Path, "reason", err)
			return err
		}
		return fd.Close()
	}

	resourceName := fmt.Sprintf("%s/blobs/%s/%d", defaultInstance, f.Digest, f.Size)
	stream, err := client.Read(ctx, &bytestream.ReadRequest{ResourceName: resourceName})
	if err != nil {
		slog.ErrorContext(ctx, "failed to create read stream", "digest", f.Digest, "reason", err)
		return err
	}

	if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		slog.ErrorContext(ctx, "failed to create directory", "path", f.Path, "reason", err)
		return err
	}

	fd, err := os.Create(f.Path)
	if err != nil {
		slog.ErrorContext(ctx, "failed to create file", "path", f.Path, "reason", err)
		return err
	}

	hasher := sha256.New()
	w := io.MultiWriter(fd, hasher)

	var written int64
	for {
		resp, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			_ = fd.Close()
			slog.ErrorContext(ctx, "failed to receive chunk", "digest", f.Digest, "reason", err)
			return err
		}
		n, err := w.Write(resp.Data)
		if err != nil {
			_ = fd.Close()
			slog.ErrorContext(ctx, "failed to write chunk", "path", f.Path, "reason", err)
			return err
		}
		written += int64(n)
	}

	if err := fd.Close(); err != nil {
		slog.ErrorContext(ctx, "failed to close file", "path", f.Path, "reason", err)
		return err
	}

	if written != f.Size {
		slog.ErrorContext(ctx, "download incomplete", "path", f.Path, "expected", f.Size, "downloaded", written)
		return ErrIncompleteDownload
	}

	if got := hex.EncodeToString(hasher.Sum(nil)); got != f.Digest {
		slog.ErrorContext(ctx, "digest mismatch", "path", f.Path, "expected", f.Digest, "got", got)
		return ErrDigestMismatch
	}

	return nil
}

// downloadWorker is a persistent worker that reads from c.downloadCh and downloads files with dedup.
func downloadWorker(c *Client) {
	defer c.wg.Done()
	for job := range c.downloadCh {
		err := c.dedupDownload(job.file)
		if err != nil {
			slog.Error("download failed", "path", job.file.Path, "reason", err)
			select {
			case job.errc <- err:
			default:
			}
			job.wg.Done()
			continue
		}
		select {
		case job.out <- Result{Size: job.file.Size}:
		case <-job.ctx.Done():
		}
		job.wg.Done()
	}
}

// copyFile copies src to dst, creating parent directories as needed.
func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	sf, err := os.Open(src)
	if err != nil {
		return err
	}
	defer sf.Close()
	df, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(df, sf); err != nil {
		_ = df.Close()
		return err
	}
	return df.Close()
}
