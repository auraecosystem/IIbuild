// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/google/uuid"
	"google.golang.org/genproto/googleapis/bytestream"
)

// ErrIncompleteUpload is returned when the server reports a committed size
// that does not match the expected file size.
var ErrIncompleteUpload = errors.New("upload incomplete")

// uploadBlob uploads a single file to the ByteStream service using the provided buffer.
func uploadBlob(ctx context.Context, client bytestream.ByteStreamClient, instance string, f DigestedFile, buf []byte) error {
	if f.Size == 0 {
		return nil
	}

	fd, err := os.Open(f.Path)
	if err != nil {
		slog.ErrorContext(ctx, "failed to open file", "path", f.Path, "reason", err)
		return err
	}

	stream, err := client.Write(ctx)
	if err != nil {
		_ = fd.Close()
		slog.ErrorContext(ctx, "failed to create write stream", "path", f.Path, "reason", err)
		return err
	}

	resourceName := fmt.Sprintf("%s/uploads/%s/blobs/%s/%d", instance, uuid.New(), f.Digest, f.Size)
	writeReq := &bytestream.WriteRequest{
		ResourceName: resourceName,
	}

	for ctx.Err() == nil {
		n, err := fd.Read(buf)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			_ = fd.Close()
			slog.ErrorContext(ctx, "failed to read file", "path", f.Path, "reason", err)
			return err
		}

		writeReq.Data = buf[:n]
		writeReq.FinishWrite = writeReq.WriteOffset+int64(n) == f.Size
		if err = stream.Send(writeReq); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			_ = fd.Close()
			slog.ErrorContext(ctx, "failed to send chunk", "path", f.Path, "reason", err)
			return err
		}

		// Clear the resource name after the first request, as it is only needed in
		// the first request and we can save some bandwidth by not sending it again.
		writeReq.ResourceName = ""

		writeReq.WriteOffset += int64(n)
	}

	if err = fd.Close(); err != nil {
		slog.ErrorContext(ctx, "failed to close file", "path", f.Path, "reason", err)
		return err
	}

	if err = ctx.Err(); err != nil {
		slog.ErrorContext(ctx, "context canceled", "path", f.Path, "reason", err)
		return err
	}

	res, err := stream.CloseAndRecv()
	if err != nil {
		slog.ErrorContext(ctx, "failed to close stream and receive response", "path", f.Path, "reason", err)
		return err
	}

	if res.CommittedSize != f.Size {
		slog.ErrorContext(ctx, "upload incomplete", "path", f.Path, "expected", f.Size, "committed", res.CommittedSize)
		return ErrIncompleteUpload
	}

	return nil
}

// uploadWorker is a persistent worker that reads from c.uploadCh and uploads files with dedup.
func uploadWorker(c *Client) {
	defer c.wg.Done()
	buf := make([]byte, c.opts.UploadChunkSize)
	for job := range c.uploadCh {
		result, err := c.dedupUpload(job.file, buf)
		if err != nil {
			slog.Error("upload failed", "path", job.file.Path, "reason", err)
			select {
			case job.errc <- err:
			default:
			}
			job.wg.Done()
			continue
		}
		select {
		case job.out <- result:
		case <-job.ctx.Done():
		}
		job.wg.Done()
	}
}
