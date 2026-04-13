// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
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

type digestSourceReader struct {
	r      io.ReadCloser
	ctx    context.Context
	n      int
	err    error
	c      *Client
	cancel context.CancelFunc
}

func (r *digestSourceReader) Read(buf []byte) (int, error) {
	n, err := r.r.Read(buf)
	r.n += n
	if err != nil && err != io.EOF {
		// The inactivity watchdog cancels with codes.Aborted as the
		// cause; grpc surfaces the resulting context cancellation as
		// codes.Canceled. Translate so retry.Do sees a retryable
		// Aborted stall instead of a non-retryable Canceled that
		// would abort the caller mid-read.
		if cause := context.Cause(r.ctx); cause != nil && status.Code(cause) == codes.Aborted {
			r.err = cause
			return n, cause
		}
		r.err = err
	}
	return n, err
}

func (r *digestSourceReader) Close() error {
	defer r.r.Close()
	// Drain any remaining data and EOF from the underlying ByteStream
	// before cancel so grpc observes a clean close instead of
	// Canceled. Bounded by defaultStreamDrainTimeout so a wedged
	// server cannot stall the caller; on timeout, cancel preempts
	// the drain goroutine so the deferred rd.Close above is safe.
	drainStream(defaultStreamDrainTimeout, r.cancel, func() {
		io.Copy(io.Discard, r.r)
	})
	r.c.m.ReadDone(r.n, r.err)
	if r.cancel != nil {
		r.cancel()
	}
	return nil
}

type digestSource struct {
	c     *Client
	d     digest.Digest
	fname string
}

func (s digestSource) Open(ctx context.Context) (io.ReadCloser, error) {
	// The context passed to bytestreamio.Open is used for the gRPC stream.
	// We need to cancel this context to close the stream when we are done reading
	// or if an error occurs during setup, otherwise we leak the stream until the
	// parent context (step context) is canceled.
	//
	// Use cancelCause so the inactivity watchdog (started below) can set
	// a distinct Aborted cause. Without it, the gRPC error surfaces as
	// Canceled and retry.Do cannot tell a deliberate watchdog abort from
	// an ordinary caller cancellation.
	ctx, cancelCause := context.WithCancelCause(ctx)
	cancel := func() { cancelCause(nil) }
	r, err := bytestreamio.Open(ctx, bpb.NewByteStreamClient(s.c.casConn), s.c.resourceName(s.d))
	if err != nil {
		s.c.m.ReadDone(0, err)
		return nil, err
	}
	pr := s.c.startReadWatchdog(ctx, cancelCause, r, s.d, firstByteTimeout, stallTimeout)
	rd, err := s.c.newDecoder(pr, s.d)
	if err != nil {
		cancel()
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
	return &digestSourceReader{r: rd, ctx: ctx, c: s.c, cancel: cancel}, err
}

func (s digestSource) String() string {
	return fmt.Sprintf("digest-data-in-cas:%s for %s", s.d, s.fname)
}
