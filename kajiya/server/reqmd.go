// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package server

import (
	"context"
	"fmt"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

// requestMetadataKey is the gRPC binary metadata key used by REAPI clients to
// attach a RequestMetadata proto to every RPC.
const requestMetadataKey = "build.bazel.remote.execution.v2.requestmetadata-bin"

// RequestMetadata extracts and unmarshals the REAPI RequestMetadata that
// clients attach to outgoing RPCs in the
// "build.bazel.remote.execution.v2.requestmetadata-bin" binary metadata key.
// Returns (nil, nil) if no metadata was attached — RequestMetadata is
// optional per the spec.
func RequestMetadata(ctx context.Context) (*repb.RequestMetadata, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, nil
	}
	bmdStrs, ok := md[requestMetadataKey]
	if !ok {
		return nil, nil
	}
	if len(bmdStrs) != 1 {
		return nil, fmt.Errorf("expected exactly one %q metadata entry, got %d", requestMetadataKey, len(bmdStrs))
	}
	bmd := &repb.RequestMetadata{}
	if err := proto.Unmarshal([]byte(bmdStrs[0]), bmd); err != nil {
		return nil, fmt.Errorf("failed to unmarshal request metadata: %w", err)
	}
	return bmd, nil
}

// InvocationID returns the tool_invocation_id from the incoming RPC's
// RequestMetadata, or "" if no metadata was attached or the field is empty.
// Malformed metadata is silently treated as "" so that a single misbehaving
// client cannot block CAS RPCs that key off the invocation id.
func InvocationID(ctx context.Context) string {
	md, err := RequestMetadata(ctx)
	if err != nil || md == nil {
		return ""
	}
	return md.ToolInvocationId
}
