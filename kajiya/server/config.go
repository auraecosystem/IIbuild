// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package server provides shared configuration for all Kajiya services.
package server

import (
	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/digest"
)

// Config holds shared configuration for all Kajiya services.
type Config struct {
	MaxBatchTotalSizeBytes int64
}

// GRPCMaxRecvMsgSize returns the maximum gRPC receive message size needed to
// accommodate the configured MaxBatchTotalSizeBytes. It computes the exact
// worst-case protobuf-encoded message size for a single blob batch, accounting
// for ZSTD compression overhead on non-compressible data, protobuf field
// encoding overhead, and the message nesting structure.
//
// The gRPC default of 4 MiB is used as a minimum.
func (c Config) GRPCMaxRecvMsgSize() int {
	const defaultSize = 4 * 1024 * 1024 // 4 MiB (gRPC default)
	if c.MaxBatchTotalSizeBytes <= 0 {
		return defaultSize
	}

	// Calculate the worst-case ZSTD compressed size for non-compressible
	// data. We use default encoder settings matching the server's encoder
	// pool (zstd.NewWriter(nil)).
	enc, _ := zstd.NewWriter(nil)
	defer enc.Close()
	maxDataSize := int64(enc.MaxEncodedSize(int(c.MaxBatchTotalSizeBytes)))
	dummyData := make([]byte, maxDataSize)

	// The worst case is a single blob of MaxBatchTotalSizeBytes
	// (uncompressed), ZSTD-compressed to maxDataSize bytes, because a
	// single large blob maximizes the ZSTD overhead ratio.
	// BatchUpdateBlobsRequest (received by server).
	batchUpdateSize := proto.Size(&repb.BatchUpdateBlobsRequest{
		Requests: []*repb.BatchUpdateBlobsRequest_Request{
			{
				Digest: &repb.Digest{
					Hash:      digest.Empty.Hash,
					SizeBytes: maxDataSize,
				},
				Data:       dummyData,
				Compressor: repb.Compressor_ZSTD,
			},
		},
		DigestFunction: repb.DigestFunction_SHA256,
	})

	// BatchReadBlobsResponse (sent by server, received by client).
	batchReadRespSize := proto.Size(&repb.BatchReadBlobsResponse{
		Responses: []*repb.BatchReadBlobsResponse_Response{
			{
				Digest:     digest.Empty.ToProto(),
				Data:       dummyData,
				Status:     status.New(codes.OK, "").Proto(),
				Compressor: repb.Compressor_ZSTD,
			},
		},
	})

	return max(batchUpdateSize, batchReadRespSize, defaultSize)
}
