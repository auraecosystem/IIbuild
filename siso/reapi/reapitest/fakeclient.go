// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapitest

import (
	"context"
	"errors"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	semverpb "github.com/bazelbuild/remote-apis/build/bazel/semver"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/build/cachestore"
	"go.chromium.org/build/siso/o11y/iometrics"
	"go.chromium.org/build/siso/reapi/digest"
)

var errNotConnected = errors.New("fake reapi client: not connected")

// FakeClient is a fake reapi.Client that returns errors on all operations.
// Use it in tests that need a non-nil reapi.Client but don't actually
// perform remote execution or cache operations.
type FakeClient struct{}

func (c *FakeClient) Get(ctx context.Context, d digest.Digest, name string) ([]byte, error) {
	return nil, errNotConnected
}

func (c *FakeClient) Missing(ctx context.Context, blobs []digest.Digest) ([]digest.Digest, error) {
	return nil, errNotConnected
}

func (c *FakeClient) UploadAll(ctx context.Context, ds *digest.Store) (int, error) {
	return 0, errNotConnected
}

func (c *FakeClient) ExecuteAndWait(ctx context.Context, req *rpb.ExecuteRequest, opts ...grpc.CallOption) (string, *rpb.ExecuteResponse, error) {
	return "", nil, errNotConnected
}

func (c *FakeClient) FetchTree(ctx context.Context, dirname string, d digest.Digest, ds *digest.Store) (*rpb.Directory, error) {
	return nil, errNotConnected
}

func (c *FakeClient) GetActionResult(ctx context.Context, d digest.Digest) (*rpb.ActionResult, error) {
	return nil, errNotConnected
}

func (c *FakeClient) UpdateActionResult(ctx context.Context, d digest.Digest, result *rpb.ActionResult) error {
	return errNotConnected
}

func (c *FakeClient) Proto(ctx context.Context, d digest.Digest, p proto.Message) error {
	return errNotConnected
}

func (c *FakeClient) CacheStore() cachestore.CacheStore {
	return nil
}

func (c *FakeClient) IOMetrics() *iometrics.IOMetrics {
	return nil
}

func (c *FakeClient) APIVersion() *semverpb.SemVer {
	return nil
}

func (c *FakeClient) Instance() string {
	return ""
}

func (c *FakeClient) Init(ctx context.Context) error {
	return nil
}

func (c *FakeClient) CheckWritable(ctx context.Context) error {
	return errNotConnected
}

func (c *FakeClient) FileURI(d digest.Digest) string {
	return ""
}

func (c *FakeClient) NewContext(ctx context.Context, rmd *rpb.RequestMetadata) context.Context {
	return ctx
}

func (c *FakeClient) Close() error {
	return nil
}
