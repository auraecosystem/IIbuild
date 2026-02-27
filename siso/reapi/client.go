// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	semverpb "github.com/bazelbuild/remote-apis/build/bazel/semver"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/build/cachestore"
	"go.chromium.org/build/siso/o11y/iometrics"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/native"
	"go.chromium.org/build/siso/reapi/reapiopts"
	"go.chromium.org/build/siso/reapi/sdkclient"
)

// Client is an interface for interacting with the Remote Execution API.
// The existing reapi.Client satisfies this interface.
type Client interface {
	// Get fetches the content of a blob from CAS by digest.
	Get(ctx context.Context, d digest.Digest, name string) ([]byte, error)

	// Missing returns digests of missing blobs in the CAS.
	Missing(ctx context.Context, blobs []digest.Digest) ([]digest.Digest, error)

	// UploadAll uploads all blobs in the digest store that are missing in the CAS.
	UploadAll(ctx context.Context, ds *digest.Store) (int, error)

	// ExecuteAndWait executes an action and waits for the result.
	ExecuteAndWait(ctx context.Context, req *rpb.ExecuteRequest, opts ...grpc.CallOption) (string, *rpb.ExecuteResponse, error)

	// FetchTree fetches a directory tree by digest and populates the digest store.
	FetchTree(ctx context.Context, dirname string, d digest.Digest, ds *digest.Store) (*rpb.Directory, error)

	// GetActionResult gets the action result by the action digest.
	GetActionResult(ctx context.Context, d digest.Digest) (*rpb.ActionResult, error)

	// UpdateActionResult updates the action result by the action digest.
	UpdateActionResult(ctx context.Context, d digest.Digest, result *rpb.ActionResult) error

	// Proto fetches the contents of a digest and unmarshals it into a proto message.
	Proto(ctx context.Context, d digest.Digest, p proto.Message) error

	// CacheStore returns a CacheStore backed by this client.
	CacheStore() cachestore.CacheStore

	// IOMetrics returns the IO metrics of the client.
	IOMetrics() *iometrics.IOMetrics

	// APIVersion returns the API version to use.
	APIVersion() *semverpb.SemVer

	// Instance returns the REAPI instance name.
	Instance() string

	// Init initializes the client (e.g. fetches capabilities, negotiates compression).
	// Some implementations may be a no-op if initialization happens at creation time.
	Init(ctx context.Context) error

	// CheckWritable checks whether the REAPI instance has write permission.
	CheckWritable(ctx context.Context) error

	// FileURI returns a bytestream URI for the given digest.
	FileURI(d digest.Digest) string

	// NewContext returns a new context with the given request metadata attached.
	NewContext(ctx context.Context, rmd *rpb.RequestMetadata) context.Context

	// Close closes the client and releases resources.
	Close() error
}

// New creates a new reapiclient.Client. If opt.UseSDKClient is set, it uses
// the remote-apis-sdks implementation; otherwise it uses the built-in gRPC client.
func New(ctx context.Context, cr cred.Cred, opt reapiopts.Option) (Client, error) {
	if opt.UseSDKClient {
		return sdkclient.New(ctx, cr, opt)
	}
	return native.New(ctx, cr, opt)
}
