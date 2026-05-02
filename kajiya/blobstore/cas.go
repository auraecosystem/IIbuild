// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/server"
)

// FindMissingBlobs implements the ContentAddressableStorage.FindMissingBlobs RPC.
func (s *Service) FindMissingBlobs(ctx context.Context, request *repb.FindMissingBlobsRequest) (resp *repb.FindMissingBlobsResponse, err error) {
	defer func() {
		if err != nil {
			slog.Error("FindMissingBlobs", "blobs", len(request.BlobDigests), "error", err)
		} else {
			slog.Info("FindMissingBlobs", "blobs", len(request.BlobDigests), "missing", len(resp.MissingBlobDigests))
		}
	}()

	// If the client explicitly specifies a DigestFunction, ensure that it's SHA256.
	if request.DigestFunction != repb.DigestFunction_UNKNOWN && request.DigestFunction != repb.DigestFunction_SHA256 {
		return nil, status.Errorf(codes.InvalidArgument, "hash function %q is not supported", request.DigestFunction.String())
	}

	// In simulate-empty-CAS mode the client should see a freshly empty CAS
	// per tool_invocation_id, regardless of what's actually on disk.
	has := s.cas.Has
	if s.vp != nil {
		invID := server.InvocationID(ctx)
		has = func(d digest.Digest) bool { return s.vp.Has(invID, d) }
	}

	var dcInvID string
	if s.dc != nil {
		dcInvID = server.InvocationID(ctx)
	}

	// Filter the list in place so that only the missing blobs remain.
	n := 0
	for _, d := range request.BlobDigests {
		dg, err := digest.NewFromProto(d)
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "invalid digest: %v", err)
		}
		if s.dc != nil && !s.dc.NoteQuery(dcInvID, dg) {
			slog.Error("strict dedupe: FindMissingBlobs queried same blob twice", "digest", dg, "tool_invocation_id", dcInvID)
		}
		if !has(dg) {
			request.BlobDigests[n] = d
			n++
		}
	}
	request.BlobDigests = request.BlobDigests[:n]

	// Return the list of missing blobs to the client.
	return &repb.FindMissingBlobsResponse{
		MissingBlobDigests: request.BlobDigests,
	}, nil
}

// BatchUpdateBlobs implements the ContentAddressableStorage.BatchUpdateBlobs RPC.
func (s *Service) BatchUpdateBlobs(ctx context.Context, request *repb.BatchUpdateBlobsRequest) (resp *repb.BatchUpdateBlobsResponse, err error) {
	defer func() {
		if err != nil {
			slog.Error("BatchUpdateBlobs", "blobs", len(request.Requests), "error", err)
		} else {
			slog.Info("BatchUpdateBlobs", "blobs", len(request.Requests))
		}
	}()

	// If the client explicitly specifies a DigestFunction, ensure that it's SHA256.
	if request.DigestFunction != repb.DigestFunction_UNKNOWN && request.DigestFunction != repb.DigestFunction_SHA256 {
		return nil, status.Errorf(codes.InvalidArgument, "hash function %q is not supported", request.DigestFunction.String())
	}

	// Enforce the max batch total size limit.
	if s.config.MaxBatchTotalSizeBytes > 0 {
		var totalSize int64
		for _, blob := range request.Requests {
			totalSize += blob.Digest.SizeBytes
		}
		if totalSize > s.config.MaxBatchTotalSizeBytes {
			return nil, status.Errorf(codes.InvalidArgument, "total batch size %d exceeds the maximum allowed %d bytes", totalSize, s.config.MaxBatchTotalSizeBytes)
		}
	}

	// Prepare a response that we can fill in. Per the REAPI spec the
	// individual blob requests "may succeed or fail independently", so
	// per-blob failures (decompress error, digest mismatch, CAS write
	// error) are reported on the corresponding responses[i].status rather
	// than aborting the whole batch with an RPC-level error.
	response := &repb.BatchUpdateBlobsResponse{
		Responses: make([]*repb.BatchUpdateBlobsResponse_Response, 0, len(request.Requests)),
	}

	var invID string
	if s.vp != nil || s.dc != nil {
		invID = server.InvocationID(ctx)
	}

	for _, blob := range request.Requests {
		r := &repb.BatchUpdateBlobsResponse_Response{Digest: blob.Digest}

		var data []byte
		switch blob.Compressor {
		case repb.Compressor_IDENTITY:
			data = blob.Data
		case repb.Compressor_ZSTD:
			decoder := s.decoderPool.Get().(*zstd.Decoder)
			decoded, decErr := decoder.DecodeAll(blob.Data, nil)
			s.decoderPool.Put(decoder)
			if decErr != nil {
				r.Status = status.New(codes.InvalidArgument, fmt.Sprintf("failed to decompress blob: %v", decErr)).Proto()
				response.Responses = append(response.Responses, r)
				continue
			}
			data = decoded
		default:
			r.Status = status.New(codes.InvalidArgument, "unsupported compression algorithm").Proto()
			response.Responses = append(response.Responses, r)
			continue
		}

		expectedDigest, dErr := digest.NewFromProto(blob.Digest)
		if dErr != nil {
			r.Status = status.New(codes.InvalidArgument, fmt.Sprintf("invalid digest: %v", dErr)).Proto()
			response.Responses = append(response.Responses, r)
			continue
		}

		// Verify the digest before touching the CAS. If we Put first and
		// validate after, a digest mismatch leaves the (correctly hashed)
		// blob persisted under whatever digest its content actually
		// computed to — content the client never asked us to store.
		actualDigest := digest.FromBlob(data)
		if actualDigest != expectedDigest {
			r.Status = status.New(codes.InvalidArgument,
				fmt.Sprintf("digest does not match data (expected %s, actual %s)", expectedDigest, actualDigest)).Proto()
			response.Responses = append(response.Responses, r)
			continue
		}

		// In simulate mode, only persist blobs we don't already have on disk:
		// duplicates are accepted but discarded to avoid redundant SSD writes.
		// (We intentionally don't tell the client "already exists" — that
		// would leak the fact that the real CAS isn't actually empty.)
		if s.vp == nil || !s.cas.Has(expectedDigest) {
			if _, putErr := s.cas.Put(data); putErr != nil {
				r.Status = status.New(codes.Internal, fmt.Sprintf("could not store blob in CAS: %v", putErr)).Proto()
				response.Responses = append(response.Responses, r)
				continue
			}
		}
		if s.vp != nil {
			s.vp.MarkPresent(invID, expectedDigest)
		}
		if s.dc != nil && !s.dc.NoteUpload(invID, expectedDigest) {
			slog.Error("strict dedupe: BatchUpdateBlobs uploaded same blob twice", "digest", expectedDigest, "tool_invocation_id", invID)
		}

		r.Status = status.New(codes.OK, "").Proto()
		response.Responses = append(response.Responses, r)
	}

	return response, nil
}

// BatchReadBlobs implements the ContentAddressableStorage.BatchReadBlobs RPC.
func (s *Service) BatchReadBlobs(ctx context.Context, request *repb.BatchReadBlobsRequest) (resp *repb.BatchReadBlobsResponse, err error) {
	defer func() {
		if err != nil {
			slog.Error("BatchReadBlobs", "blobs", len(request.Digests), "error", err)
		} else {
			slog.Info("BatchReadBlobs", "blobs", len(request.Digests))
		}
	}()

	// If the client explicitly specifies a DigestFunction, ensure that it's SHA256.
	if request.DigestFunction != repb.DigestFunction_UNKNOWN && request.DigestFunction != repb.DigestFunction_SHA256 {
		return nil, status.Errorf(codes.InvalidArgument, "hash function %q is not supported", request.DigestFunction.String())
	}

	// Enforce the max batch total size limit.
	if s.config.MaxBatchTotalSizeBytes > 0 {
		var totalSize int64
		for _, d := range request.Digests {
			totalSize += d.SizeBytes
		}
		if totalSize > s.config.MaxBatchTotalSizeBytes {
			return nil, status.Errorf(codes.InvalidArgument, "total batch size %d exceeds the maximum allowed %d bytes", totalSize, s.config.MaxBatchTotalSizeBytes)
		}
	}

	shouldCompress := slices.Contains(request.AcceptableCompressors, repb.Compressor_ZSTD)

	// Prepare a response that we can fill in.
	response := &repb.BatchReadBlobsResponse{
		Responses: make([]*repb.BatchReadBlobsResponse_Response, 0, len(request.Digests)),
	}

	var invID string
	if s.vp != nil {
		invID = server.InvocationID(ctx)
	}

	// For each blob in the list, check if it exists in the CAS. If yes, read it from the CAS.
	for _, d := range request.Digests {
		// Parse the digest.
		dg, err := digest.NewFromProto(d)
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "invalid digest: %v", err)
		}

		// Prepare the response proto for this blob.
		r := &repb.BatchReadBlobsResponse_Response{
			Digest: d,
		}

		// In simulate mode, blobs that haven't been uploaded-or-produced in
		// this invocation are reported as missing even if the disk has them.
		if s.vp != nil && !s.vp.Has(invID, dg) {
			r.Status = status.New(codes.NotFound, "").Proto()
			response.Responses = append(response.Responses, r)
			continue
		}

		// Read the blob from the CAS.
		data, err := s.cas.Get(dg)
		if err != nil {
			if mbe := (&MissingBlobsError{}); errors.As(err, &mbe) {
				r.Status = status.New(codes.NotFound, "").Proto()
			} else {
				slog.Warn("failed to read blob", "digest", dg, "error", err)
				r.Status = status.New(codes.Internal, err.Error()).Proto()
			}
		} else {
			r.Status = status.New(codes.OK, "").Proto()
			if shouldCompress {
				r.Compressor = repb.Compressor_ZSTD
				encoder := s.encoderPool.Get().(*zstd.Encoder)
				r.Data = encoder.EncodeAll(data, nil)
				s.encoderPool.Put(encoder)
			} else {
				r.Compressor = repb.Compressor_IDENTITY
				r.Data = data
			}
		}

		response.Responses = append(response.Responses, r)
	}

	// Return the response to the client.
	return response, nil
}

// getTreeMaxResponseBytes caps each GetTreeResponse's serialized
// `directories` payload. The limit is well below the 4 MiB gRPC default so
// that proto framing, the trailing next_page_token, and any tag overhead all
// fit comfortably in a single message.
const getTreeMaxResponseBytes = 3 * 1024 * 1024

// GetTree implements the ContentAddressableStorage.GetTree RPC.
//
// The tree is flattened up-front, then streamed back to the client in chunks
// bounded by getTreeMaxResponseBytes (and, if the client provided one, by
// request.page_size). The page_token is an integer offset into the flattened
// directory list, so a client can resume a torn-down stream by re-issuing the
// RPC with the last next_page_token it observed.
func (s *Service) GetTree(request *repb.GetTreeRequest, treeServer repb.ContentAddressableStorage_GetTreeServer) (err error) {
	defer func() {
		if err != nil {
			slog.Error("GetTree", "digest", request.RootDigest, "error", err)
		} else {
			slog.Info("GetTree", "digest", request.RootDigest)
		}
	}()

	// If the client explicitly specifies a DigestFunction, ensure that it's SHA256.
	if request.DigestFunction != repb.DigestFunction_UNKNOWN && request.DigestFunction != repb.DigestFunction_SHA256 {
		return status.Errorf(codes.InvalidArgument, "hash function %q is not supported", request.DigestFunction.String())
	}

	// Parse the digest.
	d, err := digest.NewFromProto(request.RootDigest)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "invalid digest: %v", err)
	}

	// In simulate mode, refuse to flatten a tree whose root isn't virtually
	// present for this invocation, even if the on-disk CAS has it.
	if s.vp != nil && !s.vp.Has(server.InvocationID(treeServer.Context()), d) {
		return status.Errorf(codes.NotFound, "root directory not found: %s", d)
	}

	// Decode the page_token (an offset into the flattened directory list).
	start := 0
	if request.PageToken != "" {
		n, err := strconv.Atoi(request.PageToken)
		if err != nil || n < 0 {
			return status.Errorf(codes.InvalidArgument, "invalid page_token %q", request.PageToken)
		}
		start = n
	}

	// Flatten the directory tree.
	_, dirs, err := s.cas.FlattenDirectory(d)
	if err != nil {
		var mbe *MissingBlobsError
		if errors.As(err, &mbe) {
			return status.Errorf(codes.NotFound, "root directory not found: %v", err)
		}
		return err
	}

	if start > len(dirs) {
		return status.Errorf(codes.InvalidArgument, "page_token offset %d exceeds tree size %d", start, len(dirs))
	}

	pageSize := int(request.PageSize)

	// Stream chunks bounded by serialized size and (if set) page_size.
	for i := start; i < len(dirs); {
		// Determine the largest j such that dirs[i:j] still fits within
		// our budgets. Always include at least one directory per response
		// so we make progress even if a single directory exceeds the
		// size budget; gRPC will reject it on the client side, but
		// failing that one entry is better than spinning forever.
		j := i
		var size int
		for ; j < len(dirs); j++ {
			dirSize := proto.Size(dirs[j])
			if j > i && size+dirSize > getTreeMaxResponseBytes {
				break
			}
			if pageSize > 0 && j-i >= pageSize {
				break
			}
			size += dirSize
		}

		resp := &repb.GetTreeResponse{Directories: dirs[i:j]}
		if j < len(dirs) {
			resp.NextPageToken = strconv.Itoa(j)
		}
		if err := treeServer.Send(resp); err != nil {
			return err
		}
		i = j
	}

	return nil
}
