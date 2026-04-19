// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"bytes"
	"context"
	"fmt"
	"io"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	bpb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/reapi/bytestreamio"
	"go.chromium.org/build/siso/reapi/digest"
)

// CacheStore provides a thin wrapper around REAPI client that gets and uploads blobs and action results.
type CacheStore struct {
	client *Client
}

// CacheStore returns cache store of the client.
func (c *Client) CacheStore() CacheStore {
	return CacheStore{
		client: c,
	}
}

func (c CacheStore) String() string {
	return fmt.Sprintf("cachestore:reapi addr:%s instance:%s", c.client.opt.Address, c.client.opt.Instance)
}

// GetActionResult gets action result for the action identified by the digest.
func (c CacheStore) GetActionResult(ctx context.Context, d digest.Digest) (*rpb.ActionResult, error) {
	return c.client.GetActionResult(ctx, d)
}

// SetActionResult sets action result for the action identified by the digest.
// If a failing action is provided, caching will be skipped.
func (c CacheStore) SetActionResult(ctx context.Context, d digest.Digest, ar *rpb.ActionResult) error {
	// Intentionally no-op. Setting the action result could allow a malicious
	// actor to perform arbitrary code execution.
	// May reconsider in the future for trusted workers, but for now, do nothing.

	// Intentionally return no error, as it is intended for this function to be
	// called.
	return nil
}

// GetContent gets contents for the fname identified by the digest.
func (c CacheStore) GetContent(ctx context.Context, d digest.Digest, fname string) ([]byte, error) {
	return c.client.Get(ctx, d, fname)
}

// SetContent sets contents for the fname identified by the digest.
func (c CacheStore) SetContent(ctx context.Context, d digest.Digest, fname string, content []byte) error {
	data := digest.FromBytes(fname, content)
	if d != data.Digest() {
		return fmt.Errorf("digest mismatch: d=%s content=%s", d, data.Digest())
	}
	ds := digest.NewStore()
	ds.Set(data)
	_, err := c.client.UploadAll(ctx, ds)
	return err
}

// HasContent returns whether digest is in cache store.
func (c CacheStore) HasContent(ctx context.Context, d digest.Digest) bool {
	missing, err := c.client.Missing(ctx, []digest.Digest{d})
	if err != nil {
		clog.Warningf(ctx, "failed to call missing [%s]: %v", d, err)
		return false
	}
	return len(missing) != 1
}

// Source returns digest source for fname identified by the digest.
func (c CacheStore) Source(_ context.Context, d digest.Digest, fname string) digest.Source {
	return digestSource{
		c:     c.client,
		d:     d,
		fname: fname,
	}
}

type digestSource struct {
	c     *Client
	d     digest.Digest
	fname string
}

func (s digestSource) Open(ctx context.Context) (io.ReadCloser, error) {
	// Use cancelCause so the inactivity watchdog (started below) can set
	// a distinct Aborted cause. Without it, the gRPC error surfaces as
	// Canceled and retry.Do cannot tell a deliberate watchdog abort from
	// an ordinary caller cancellation.
	ctx, cancelCause := context.WithCancelCause(ctx)
	cancel := func() { cancelCause(nil) }
	r, err := bytestreamio.Open(ctx, bpb.NewByteStreamClient(s.c.casConn), s.c.resourceName(s.d))
	if err != nil {
		cancel()
		s.c.m.ReadDone(0, err)
		return nil, err
	}
	defer r.Close()
	pr := s.c.startReadWatchdog(ctx, cancelCause, r, s.d, firstByteTimeout, stallTimeout)
	buf, err := s.c.readAndDecompress(pr, s.d, getDecompressedBuf(s.d.SizeBytes))
	cancel()
	if err != nil {
		// If the watchdog tripped, surface the Aborted cause so retry
		// logic upstream (if any) can distinguish it from a plain
		// context cancellation.
		if cause := context.Cause(ctx); cause != nil && status.Code(cause) == codes.Aborted {
			s.c.m.ReadDone(0, cause)
			return nil, cause
		}
		s.c.m.ReadDone(0, err)
		return nil, err
	}
	s.c.m.ReadDone(len(buf), nil)
	return &pooledBufReader{Reader: bytes.NewReader(buf), buf: buf}, nil
}

// Size returns the decompressed blob size. Combined with DownloadTo it
// lets callers that know the destination up front (osfs mmap fast
// path) avoid allocating a heap buffer for the decompressed output.
func (s digestSource) Size() int64 {
	return s.d.SizeBytes
}

// DownloadTo downloads the blob identified by s.d and writes its bytes
// into dst. dst must have cap >= s.Size(); any existing contents are
// overwritten. The returned slice has len == s.Size() and shares dst's
// backing array, so a caller that mmap'd a destination file can point
// dst at the mapped pages and get zero-copy decompression.
func (s digestSource) DownloadTo(ctx context.Context, dst []byte) ([]byte, error) {
	if int64(cap(dst)) < s.d.SizeBytes {
		return dst[:0], fmt.Errorf("digestSource.DownloadTo: dst cap=%d < size=%d", cap(dst), s.d.SizeBytes)
	}
	ctx, cancelCause := context.WithCancelCause(ctx)
	defer cancelCause(nil)
	r, err := bytestreamio.Open(ctx, bpb.NewByteStreamClient(s.c.casConn), s.c.resourceName(s.d))
	if err != nil {
		s.c.m.ReadDone(0, err)
		return dst[:0], err
	}
	defer r.Close()
	pr := s.c.startReadWatchdog(ctx, cancelCause, r, s.d, firstByteTimeout, stallTimeout)
	result, err := s.c.readAndDecompressInto(pr, s.d, dst[:0])
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && status.Code(cause) == codes.Aborted {
			s.c.m.ReadDone(len(result), cause)
			return result, cause
		}
		s.c.m.ReadDone(len(result), err)
		return result, err
	}
	s.c.m.ReadDone(len(result), nil)
	return result, nil
}

type pooledBufReader struct {
	*bytes.Reader
	buf []byte
}

func (r *pooledBufReader) Close() error {
	decompressedBufPool.Put(r.buf[:0])
	r.buf = nil
	return nil
}

func (s digestSource) String() string {
	return fmt.Sprintf("digest-data-in-cas:%s for %s", s.d, s.fname)
}
