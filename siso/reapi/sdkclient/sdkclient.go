// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package sdkclient implements the reapiclient.Client interface using the
// remote-apis-sdks library.
package sdkclient

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"sync"
	"time"

	oppb "cloud.google.com/go/longrunning/autogen/longrunningpb"
	sdkclient "github.com/bazelbuild/remote-apis-sdks/go/pkg/client"
	"github.com/bazelbuild/remote-apis-sdks/go/pkg/contextmd"
	sdkdigest "github.com/bazelbuild/remote-apis-sdks/go/pkg/digest"
	"github.com/bazelbuild/remote-apis-sdks/go/pkg/uploadinfo"
	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	semverpb "github.com/bazelbuild/remote-apis/build/bazel/semver"
	"google.golang.org/grpc"
	"google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/iometrics"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/reapiopts"
	"go.chromium.org/build/siso/version"
)

// Client wraps the remote-apis-sdks Client to implement reapi.Client.
type Client struct {
	sdk        *sdkclient.Client
	opt        reapiopts.Option
	apiVersion *semverpb.SemVer
	m          *iometrics.IOMetrics

	// knownDigests tracks blobs confirmed to be in CAS, avoiding
	// redundant MissingBlobs RPCs across successive UploadAll calls.
	knownDigests sync.Map
}

// New creates a new SDK-based REAPI client.
func New(ctx context.Context, cr cred.Cred, opt reapiopts.Option) (*Client, error) {
	if opt.Address == "" {
		return nil, fmt.Errorf("no reapi address")
	}
	clog.Infof(ctx, "sdkclient: address: %q instance: %q", opt.Address, opt.Instance)

	params := sdkclient.DialParams{
		Service:    opt.Address,
		CASService: opt.CASAddress,
	}

	if opt.ConnPool > 0 {
		params.MaxConcurrentRequests = uint32(opt.ConnPool)
	}

	switch {
	case opt.Insecure:
		params.NoSecurity = true
	case cr.Type == "google-application-default":
		params.UseApplicationDefault = true
	case cr.Type == "mTLS":
		params.TLSClientAuthCert = opt.TLSClientAuthCert
		params.TLSClientAuthKey = opt.TLSClientAuthKey
		params.NoAuth = true
	default:
		if perRPC := cr.PerRPCCredentials(); perRPC != nil {
			params.UseExternalAuthToken = true
			params.ExternalPerRPCCreds = &sdkclient.PerRPCCreds{Creds: perRPC}
		}
	}

	if opt.TLSCACert != "" {
		params.TLSCACertFile = opt.TLSCACert
	}

	var dialOpts []grpc.DialOption
	dialOpts = append(dialOpts, grpc.WithKeepaliveParams(keepalive.ClientParameters{
		Time:                opt.KeepAliveParams.Time,
		Timeout:             opt.KeepAliveParams.Timeout,
		PermitWithoutStream: opt.KeepAliveParams.PermitWithoutStream,
	}))
	if opt.EnableGRPCCompression {
		dialOpts = append(dialOpts, grpc.WithDefaultCallOptions(grpc.UseCompressor(gzip.Name)))
	}
	params.DialOpts = dialOpts

	var sdkOpts []sdkclient.Opt
	if opt.CompressedBlob > 0 && !opt.EnableGRPCCompression {
		sdkOpts = append(sdkOpts, sdkclient.CompressedBytestreamThreshold(opt.CompressedBlob))
	}
	// The SDK's DefaultRPCTimeouts has no "Read" or "Write" entries,
	// so ByteStream operations fall through to the 20-second "default"
	// timeout. Under heavy concurrency (many remote cache misses),
	// individual Recv/Send calls can exceed 20s, causing cascading
	// timeouts, retries, and wasted bandwidth. Set them to 0 (no
	// per-call timeout) to match the built-in client behavior; the
	// overall step context timeout still applies.
	sdkOpts = append(sdkOpts, sdkclient.RPCTimeouts(map[string]time.Duration{
		"Read":  0,
		"Write": 0,
	}))

	sdk, err := sdkclient.NewClient(ctx, opt.Instance, params, sdkOpts...)
	if err != nil {
		return nil, fmt.Errorf("sdkclient: failed to create client: %w", err)
	}

	caps, err := sdk.GetCapabilities(ctx)
	if err != nil {
		sdk.Close()
		return nil, fmt.Errorf("sdkclient: failed to get capabilities: %w", err)
	}

	var apiVersion *semverpb.SemVer
	if opt.REAPIVersion != "" {
		var major, minor int32
		if _, err := fmt.Sscanf(opt.REAPIVersion, "v%d.%d", &major, &minor); err == nil {
			apiVersion = &semverpb.SemVer{Major: major, Minor: minor}
		}
	}
	if apiVersion == nil {
		apiVersion = caps.GetHighApiVersion()
	}

	return &Client{
		sdk:        sdk,
		opt:        opt,
		apiVersion: apiVersion,
		m:          iometrics.New("sdkclient"),
	}, nil
}

// NewFromSDK creates a Client from an already-constructed SDK client.
// This is intended for tests where the SDK client is created with a
// custom connection (e.g., to a fake server).
func NewFromSDK(ctx context.Context, sdk *sdkclient.Client, opt reapiopts.Option) (*Client, error) {
	caps, err := sdk.GetCapabilities(ctx)
	if err != nil {
		return nil, fmt.Errorf("sdkclient: failed to get capabilities: %w", err)
	}

	var apiVersion *semverpb.SemVer
	if opt.REAPIVersion != "" {
		var major, minor int32
		if _, err := fmt.Sscanf(opt.REAPIVersion, "v%d.%d", &major, &minor); err == nil {
			apiVersion = &semverpb.SemVer{Major: major, Minor: minor}
		}
	}
	if apiVersion == nil {
		apiVersion = caps.GetHighApiVersion()
	}

	return &Client{
		sdk:        sdk,
		opt:        opt,
		apiVersion: apiVersion,
		m:          iometrics.New("sdkclient"),
	}, nil
}

// toSDKDigest converts a siso digest to an SDK digest.
func toSDKDigest(d digest.Digest) sdkdigest.Digest {
	return sdkdigest.Digest{Hash: d.Hash, Size: d.SizeBytes}
}

// fromSDKDigest converts an SDK digest to a siso digest.
func fromSDKDigest(d sdkdigest.Digest) digest.Digest {
	return digest.Digest{Hash: d.Hash, SizeBytes: d.Size}
}

// Get fetches the content of a blob from CAS by digest.
func (c *Client) Get(ctx context.Context, d digest.Digest, name string) ([]byte, error) {
	if d.SizeBytes == 0 {
		return nil, nil
	}
	b, _, err := c.sdk.ReadBlob(ctx, toSDKDigest(d))
	c.m.ReadDone(len(b), err)
	if err != nil {
		return nil, fmt.Errorf("sdkclient: get %s for %s: %w", d, name, err)
	}
	return b, nil
}

// Proto fetches the contents of a digest and unmarshals it into a proto message.
func (c *Client) Proto(ctx context.Context, d digest.Digest, p proto.Message) error {
	b, err := c.Get(ctx, d, fmt.Sprintf("%s -> %T", d, p))
	if err != nil {
		return err
	}
	return proto.Unmarshal(b, p)
}

// Missing returns digests of missing blobs in the CAS.
func (c *Client) Missing(ctx context.Context, blobs []digest.Digest) ([]digest.Digest, error) {
	sdkBlobs := make([]sdkdigest.Digest, len(blobs))
	for i, b := range blobs {
		sdkBlobs[i] = toSDKDigest(b)
	}
	missing, err := c.sdk.MissingBlobs(ctx, sdkBlobs)
	c.m.OpsDone(err)
	if err != nil {
		return nil, fmt.Errorf("sdkclient: find missing: %w", err)
	}
	ret := make([]digest.Digest, len(missing))
	for i, m := range missing {
		ret[i] = fromSDKDigest(m)
	}
	return ret, nil
}

// UploadAll uploads all blobs in the digest store that are missing in the CAS.
func (c *Client) UploadAll(ctx context.Context, ds *digest.Store) (int, error) {
	blobs := ds.List()
	if len(blobs) == 0 {
		return 0, nil
	}

	// Separate blobs into PathSource (local files) and non-PathSource
	// (CAS-backed or in-memory). PathSource blobs use EntryFromFile so
	// the SDK reads the file lazily only if missing. Non-PathSource
	// blobs get a MissingBlobs pre-check to avoid downloading content
	// from CAS for blobs that are already present remotely.
	var pathEntries []*uploadinfo.Entry
	var pathDigests []digest.Digest
	var nonPathSDKDigests []sdkdigest.Digest
	nonPathMap := make(map[string]digest.Digest) // hash -> siso digest
	skipped := 0

	for _, d := range blobs {
		// Skip blobs already confirmed to be in CAS.
		if _, ok := c.knownDigests.Load(d); ok {
			skipped++
			continue
		}
		src, ok := ds.GetSource(d)
		if !ok {
			continue
		}
		if ps, ok := src.(digest.PathSource); ok {
			pathEntries = append(pathEntries, uploadinfo.EntryFromFile(toSDKDigest(d), ps.Path()))
			pathDigests = append(pathDigests, d)
			continue
		}
		nonPathSDKDigests = append(nonPathSDKDigests, toSDKDigest(d))
		nonPathMap[d.Hash] = d
	}

	// Check which non-PathSource blobs are actually missing in CAS
	// before reading any content, to avoid downloading blobs from CAS
	// only to re-upload them.
	var missingEntries []*uploadinfo.Entry
	var missingDigests []digest.Digest
	if len(nonPathSDKDigests) > 0 {
		missing, err := c.sdk.MissingBlobs(ctx, nonPathSDKDigests)
		c.m.OpsDone(err)
		if err != nil {
			return 0, fmt.Errorf("sdkclient: find missing for upload: %w", err)
		}

		// Mark non-missing blobs as known for future calls.
		missingSet := make(map[string]bool, len(missing))
		for _, m := range missing {
			missingSet[m.Hash] = true
		}
		for hash, sisoD := range nonPathMap {
			if !missingSet[hash] {
				c.knownDigests.Store(sisoD, true)
			}
		}

		// Only read content for truly missing blobs.
		for _, m := range missing {
			sisoD := nonPathMap[m.Hash]
			data, ok := ds.Get(sisoD)
			if !ok {
				continue
			}
			b, err := digest.DataToBytes(ctx, data)
			if err != nil {
				clog.Warningf(ctx, "sdkclient: read %s for upload: %v", sisoD, err)
				continue
			}
			missingEntries = append(missingEntries, uploadinfo.EntryFromBlob(b))
			missingDigests = append(missingDigests, sisoD)
		}
	}

	// Combine PathSource entries and missing non-PathSource entries.
	entries := make([]*uploadinfo.Entry, 0, len(pathEntries)+len(missingEntries))
	entries = append(entries, pathEntries...)
	entries = append(entries, missingEntries...)

	if len(entries) == 0 {
		clog.Infof(ctx, "sdkclient: upload all: blobs=%d skipped=%d (all present)", len(blobs), skipped)
		return 0, nil
	}

	uploaded, totalBytes, err := c.sdk.UploadIfMissing(ctx, entries...)
	c.m.WriteDone(int(totalBytes), err)
	if err != nil {
		return 0, fmt.Errorf("sdkclient: upload: %w", err)
	}

	// After successful upload, mark all handled blobs as known.
	for _, d := range pathDigests {
		c.knownDigests.Store(d, true)
	}
	for _, d := range missingDigests {
		c.knownDigests.Store(d, true)
	}

	clog.Infof(ctx, "sdkclient: upload all: blobs=%d uploaded=%d skipped=%d bytes=%d", len(blobs), len(uploaded), skipped, totalBytes)
	return len(uploaded), nil
}

// ExecuteAndWait executes an action and waits for the result.
func (c *Client) ExecuteAndWait(ctx context.Context, req *rpb.ExecuteRequest, _ ...grpc.CallOption) (string, *rpb.ExecuteResponse, error) {
	if req.InstanceName == "" {
		req.InstanceName = c.opt.Instance
	}
	if req.ExecutionPolicy == nil && c.opt.ExecutionPriority != 0 {
		req.ExecutionPolicy = &rpb.ExecutionPolicy{
			Priority: int32(c.opt.ExecutionPriority),
		}
	}

	op, err := c.sdk.ExecuteAndWait(ctx, req)
	c.m.OpsDone(err)
	if err != nil {
		return "", nil, fmt.Errorf("sdkclient: execute: %w", err)
	}

	opName := op.GetName()
	resp := &rpb.ExecuteResponse{}
	if r, ok := op.Result.(*oppb.Operation_Response); ok && r.Response != nil {
		if err := r.Response.UnmarshalTo(resp); err != nil {
			return opName, nil, fmt.Errorf("sdkclient: unmarshal execute response: %w", err)
		}
	}
	return opName, resp, nil
}

// FetchTree fetches a directory tree by digest and populates the digest store.
func (c *Client) FetchTree(ctx context.Context, dirname string, d digest.Digest, ds *digest.Store) (*rpb.Directory, error) {
	b, err := c.Get(ctx, d, dirname)
	if err != nil {
		return nil, err
	}
	tree := &rpb.Tree{}
	if err := proto.Unmarshal(b, tree); err != nil {
		return nil, err
	}
	for _, child := range tree.Children {
		data, err := digest.FromProtoMessage(child)
		if err != nil {
			clog.Errorf(ctx, "sdkclient: digest for children %s: %v", child, err)
			continue
		}
		ds.Set(data)
	}
	return tree.Root, nil
}

// GetActionResult gets the action result by the action digest.
func (c *Client) GetActionResult(ctx context.Context, d digest.Digest) (*rpb.ActionResult, error) {
	result, err := c.sdk.GetActionResult(ctx, &rpb.GetActionResultRequest{
		InstanceName: c.opt.Instance,
		ActionDigest: d.Proto(),
	})
	c.m.OpsDone(err)
	return result, err
}

// UpdateActionResult updates the action result by the action digest.
func (c *Client) UpdateActionResult(ctx context.Context, d digest.Digest, result *rpb.ActionResult) error {
	_, err := c.sdk.UpdateActionResult(ctx, &rpb.UpdateActionResultRequest{
		InstanceName: c.opt.Instance,
		ActionDigest: d.Proto(),
		ActionResult: result,
	})
	c.m.OpsDone(err)
	return err
}

// IOMetrics returns the IO metrics of the client.
func (c *Client) IOMetrics() *iometrics.IOMetrics {
	if c == nil {
		return nil
	}
	return c.m
}

// APIVersion returns the API version to use.
func (c *Client) APIVersion() *semverpb.SemVer {
	if c == nil {
		return nil
	}
	return c.apiVersion
}

// Instance returns the REAPI instance name.
func (c *Client) Instance() string {
	if c == nil {
		return ""
	}
	return c.opt.Instance
}

// Init is a no-op for the SDK client, which initializes fully at creation time.
func (c *Client) Init(ctx context.Context) error {
	return nil
}

// CheckWritable checks whether the REAPI instance has write permission.
func (c *Client) CheckWritable(ctx context.Context) error {
	data := digest.FromBytes("empty", nil)
	ds := digest.NewStore()
	ds.Set(data)
	_, err := c.UploadAll(ctx, ds)
	if err != nil {
		return fmt.Errorf("sdkclient: failed to check writable: %w", err)
	}
	return nil
}

// FileURI returns a bytestream URI for the given digest.
func (c *Client) FileURI(d digest.Digest) string {
	return fmt.Sprintf("bytestream://%s/%s", c.opt.Address, path.Join(c.opt.Instance, "blobs", d.Hash, strconv.FormatInt(d.SizeBytes, 10)))
}

// NewContext returns a new context with the given request metadata attached.
func (c *Client) NewContext(ctx context.Context, rmd *rpb.RequestMetadata) context.Context {
	ver, err := version.Current()
	var toolName, toolVersion string
	if err == nil {
		toolName = ver.ToolName()
		toolVersion = ver.ToolVersion()
	}
	md := &contextmd.Metadata{
		ActionID:                rmd.GetActionId(),
		InvocationID:            rmd.GetToolInvocationId(),
		CorrelatedInvocationsID: rmd.GetCorrelatedInvocationsId(),
		ToolName:                toolName,
		ToolVersion:             toolVersion,
		ActionMnemonic:          rmd.GetActionMnemonic(),
		TargetID:                rmd.GetTargetId(),
		ConfigurationID:         rmd.GetConfigurationId(),
	}
	ctx, err = contextmd.WithMetadata(ctx, md)
	if err != nil {
		clog.Warningf(ctx, "contextmd.WithMetadata: %v", err)
	}
	return ctx
}

// Close closes the client and releases resources.
func (c *Client) Close() error {
	return c.sdk.Close()
}
