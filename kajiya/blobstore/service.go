// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package blobstore implements the REAPI ContentAddressableStorage and ByteStream services.
package blobstore

import (
	"bufio"
	"context"
	"sync"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"

	"go.chromium.org/build/kajiya/server"
)

// Service implements the REAPI ContentAddressableStorage and ByteStream
// services. The two RPC families are split across sibling files:
//
//   - bytestream.go — Read, Write, QueryWriteStatus, plus the resumable
//     upload state machine (partialUpload, acquirePartial, releasePartial,
//     runSweeper) and the resource-name parsers.
//   - cas.go — FindMissingBlobs, BatchUpdateBlobs, BatchReadBlobs, GetTree.
//
// Shared mutable state (codec pools, the partials map, sweeper config) lives
// here on the struct.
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
	// FindMissingBlobs / BatchUpdateBlobs / ByteStream Write log an error if
	// the client repeats a query or upload for the same digest within a
	// single tool_invocation_id. Diagnostic only — responses are unaffected.
	dc *DedupChecker

	encoderPool   sync.Pool
	decoderPool   sync.Pool
	bufWriterPool sync.Pool

	// partials holds in-flight ByteStream.Write state keyed by uploadID
	// so QueryWriteStatus and Write(write_offset > 0) can find a paused
	// upload. Entries vanish on success, on Discard, or when the idle
	// sweeper expires them.
	partialsMu sync.Mutex
	partials   map[uuid.UUID]*partialUpload

	// now is overridable in tests so the sweeper test can simulate
	// time passing without a real ticker.
	now func() time.Time
}

// newService constructs a Service without registering it on a gRPC server.
// The sweeper goroutine is started immediately and runs until ctx is
// cancelled. vp and dc may be nil; when nil, every RPC behaves exactly as
// before.
func newService(ctx context.Context, cas *ContentAddressableStorage, cfg server.Config, vp *VirtualPresence, dc *DedupChecker) *Service {
	service := &Service{
		cas:      cas,
		config:   cfg,
		vp:       vp,
		dc:       dc,
		partials: make(map[uuid.UUID]*partialUpload),
		now:      time.Now,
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
	go service.runSweeper(ctx)
	return service
}

// Register creates and registers a new Service with the given gRPC server.
// ctx governs the partial-upload sweeper goroutine; cancel it when the
// server shuts down to avoid leaking the goroutine. vp may be nil; pass a
// non-nil VirtualPresence to enable --simulate_empty_cas behaviour. dc may
// be nil; pass a non-nil DedupChecker to enable --strict_client_dedupe.
func Register(ctx context.Context, s *grpc.Server, cas *ContentAddressableStorage, cfg server.Config, vp *VirtualPresence, dc *DedupChecker) {
	service := newService(ctx, cas, cfg, vp, dc)
	bspb.RegisterByteStreamServer(s, service)
	repb.RegisterContentAddressableStorageServer(s, service)
}
