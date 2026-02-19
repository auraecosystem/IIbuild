// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package server

import (
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/digest"
)

const defaultMaxRecvMsgSize = 4 * 1024 * 1024 // 4 MiB (gRPC default)

func TestGRPCMaxRecvMsgSize_Default(t *testing.T) {
	cfg := Config{MaxBatchTotalSizeBytes: 0}
	if got, want := cfg.GRPCMaxRecvMsgSize(), defaultMaxRecvMsgSize; got != want {
		t.Errorf("GRPCMaxRecvMsgSize() = %d, want %d", got, want)
	}
}

func TestGRPCMaxRecvMsgSize_SmallValue(t *testing.T) {
	// A small MaxBatchTotalSizeBytes should still return at least the gRPC default.
	cfg := Config{MaxBatchTotalSizeBytes: 1024}
	if got, want := cfg.GRPCMaxRecvMsgSize(), defaultMaxRecvMsgSize; got < want {
		t.Errorf("GRPCMaxRecvMsgSize() = %d, want >= %d", got, defaultMaxRecvMsgSize)
	}
}

func TestGRPCMaxRecvMsgSize_LargeValue(t *testing.T) {
	cfg := Config{MaxBatchTotalSizeBytes: 100 * 1024 * 1024}
	if got, want := cfg.GRPCMaxRecvMsgSize(), 100*1024*1024; got <= want {
		t.Errorf("GRPCMaxRecvMsgSize() = %d, want > %d", got, 100*1024*1024)
	}
}

// TestGRPCMaxRecvMsgSize_MatchesProtoMarshal verifies that GRPCMaxRecvMsgSize
// is large enough to hold the actual proto.Marshal output for various
// MaxBatchTotalSizeBytes values.
func TestGRPCMaxRecvMsgSize_MatchesProtoMarshal(t *testing.T) {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	defer enc.Close()

	for _, blobSize := range []int64{1, 100, 4096, 1024 * 1024, 10 * 1024 * 1024} {
		maxDataSize := int64(enc.MaxEncodedSize(int(blobSize)))
		dummyData := make([]byte, maxDataSize)

		// Construct and marshal a BatchUpdateBlobsRequest.
		batchUpdateReq := &repb.BatchUpdateBlobsRequest{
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
		}
		updateBytes, err := proto.Marshal(batchUpdateReq)
		if err != nil {
			t.Fatalf("proto.Marshal(BatchUpdateBlobsRequest): %v", err)
		}

		// Construct and marshal a BatchReadBlobsResponse.
		batchReadResp := &repb.BatchReadBlobsResponse{
			Responses: []*repb.BatchReadBlobsResponse_Response{
				{
					Digest: &repb.Digest{
						Hash:      digest.Empty.Hash,
						SizeBytes: maxDataSize,
					},
					Data:       dummyData,
					Status:     &status.Status{},
					Compressor: repb.Compressor_ZSTD,
				},
			},
		}
		readBytes, err := proto.Marshal(batchReadResp)
		if err != nil {
			t.Fatalf("proto.Marshal(BatchReadBlobsResponse): %v", err)
		}

		cfg := Config{MaxBatchTotalSizeBytes: blobSize}
		computed := cfg.GRPCMaxRecvMsgSize()
		actualMax := max(len(updateBytes), len(readBytes))

		if computed < actualMax {
			t.Errorf("MaxBatchTotalSizeBytes=%d: GRPCMaxRecvMsgSize()=%d < actual marshaled max=%d (update=%d, read=%d)",
				blobSize, computed, actualMax, len(updateBytes), len(readBytes))
		} else {
			t.Logf("MaxBatchTotalSizeBytes=%d: GRPCMaxRecvMsgSize()=%d, actual marshaled max=%d (delta=%d)",
				blobSize, computed, actualMax, computed-actualMax)
		}
	}
}
