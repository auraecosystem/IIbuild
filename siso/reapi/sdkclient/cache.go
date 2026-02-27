// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package sdkclient

import (
	"bytes"
	"context"
	"fmt"
	"io"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/build/cachestore"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/reapi/digest"
)

// CacheStore returns a CacheStore backed by this client.
func (c *Client) CacheStore() cachestore.CacheStore {
	return cacheStore{client: c}
}

// cacheStore provides a thin wrapper around the SDK client that
// gets and uploads blobs and action results.
type cacheStore struct {
	client *Client
}

// GetActionResult gets action result for the action identified by the digest.
func (c cacheStore) GetActionResult(ctx context.Context, d digest.Digest) (*rpb.ActionResult, error) {
	return c.client.GetActionResult(ctx, d)
}

// SetActionResult sets action result for the action identified by the digest.
// Intentionally a no-op to prevent cache poisoning, matching the existing
// reapi client behavior.
func (c cacheStore) SetActionResult(ctx context.Context, d digest.Digest, ar *rpb.ActionResult) error {
	return nil
}

// GetContent gets contents for the fname identified by the digest.
func (c cacheStore) GetContent(ctx context.Context, d digest.Digest, fname string) ([]byte, error) {
	return c.client.Get(ctx, d, fname)
}

// SetContent sets contents for the fname identified by the digest.
func (c cacheStore) SetContent(ctx context.Context, d digest.Digest, fname string, content []byte) error {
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
func (c cacheStore) HasContent(ctx context.Context, d digest.Digest) bool {
	missing, err := c.client.Missing(ctx, []digest.Digest{d})
	if err != nil {
		clog.Warningf(ctx, "failed to call missing [%s]: %v", d, err)
		return false
	}
	return len(missing) != 1
}

// Source returns digest source for fname identified by the digest.
func (c cacheStore) Source(_ context.Context, d digest.Digest, fname string) digest.Source {
	return sdkDigestSource{
		client: c.client,
		d:      d,
		fname:  fname,
	}
}

// sdkDigestSource implements digest.Source by reading the full blob from CAS.
type sdkDigestSource struct {
	client *Client
	d      digest.Digest
	fname  string
}

func (s sdkDigestSource) Open(ctx context.Context) (io.ReadCloser, error) {
	b, err := s.client.Get(ctx, s.d, s.fname)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s sdkDigestSource) String() string {
	return fmt.Sprintf("sdk-digest-data-in-cas:%s for %s", s.d, s.fname)
}
