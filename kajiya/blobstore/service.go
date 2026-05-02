// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package blobstore implements the REAPI ContentAddressableStorage and ByteStream services.
package blobstore

import (
	"bufio"
	"sync"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/klauspost/compress/zstd"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"

	"go.chromium.org/build/kajiya/server"
)

// Service implements the REAPI ContentAddressableStorage and ByteStream
// services. The two RPC families are split across sibling files:
//
//   - bytestream.go — Read, Write, QueryWriteStatus, and the resource-name
//     parsers.
//   - cas.go — FindMissingBlobs, BatchUpdateBlobs, BatchReadBlobs, GetTree.
//
// Shared mutable state (codec pools) lives here on the struct.
type Service struct {
	repb.UnimplementedContentAddressableStorageServer
	bspb.UnimplementedByteStreamServer

	cas *ContentAddressableStorage

	config server.Config

	// vp is non-nil only when --simulate_empty_cas is set. When non-nil, all
	// CAS RPCs consult per-invocation virtual presence instead of the real
	// disk-backed CAS for "is this blob here?" decisions, and BatchUpdateBlobs
	// / Write also call vp.MarkPresent after a successful upload.
	vp *VirtualPresence

	// dc is non-nil only when --strict_client_dedupe is set. When non-nil,
	// FindMissingBlobs / BatchUpdateBlobs / Write call into dc to log an
	// error if the same client repeats a query or upload for the same digest
	// within one tool_invocation_id. Diagnostic only; responses are unaffected.
	dc *DedupChecker

	encoderPool   sync.Pool
	decoderPool   sync.Pool
	bufWriterPool sync.Pool
}

// Register creates and registers a new Service with the given gRPC server.
// vp may be nil; pass a non-nil VirtualPresence to enable --simulate_empty_cas
// behaviour. dc may be nil; pass a non-nil DedupChecker to enable
// --strict_client_dedupe.
func Register(s *grpc.Server, cas *ContentAddressableStorage, cfg server.Config, vp *VirtualPresence, dc *DedupChecker) {
	service := &Service{
		cas:    cas,
		config: cfg,
		vp:     vp,
		dc:     dc,
		encoderPool: sync.Pool{
			New: func() any {
				e, err := zstd.NewWriter(nil)
				if err != nil {
					panic(err)
				}
				return e
			},
		},
		decoderPool: sync.Pool{
			New: func() any {
				d, err := zstd.NewReader(nil)
				if err != nil {
					panic(err)
				}
				return d
			},
		},
		bufWriterPool: sync.Pool{
			New: func() any {
				return bufio.NewWriterSize(nil, maxChunkSize)
			},
		},
	}
	bspb.RegisterByteStreamServer(s, service)
	repb.RegisterContentAddressableStorageServer(s, service)
}
