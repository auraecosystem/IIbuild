// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/uuid"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

// Limits used when sending CAS requests upstream. These match what RBE accepts
// in practice; if a real GetCapabilities response surfaces tighter ones, we
// honor those instead via Executor.maxBatchSize.
const (
	// findMissingChunk is the maximum number of digests sent in a single
	// FindMissingBlobsRequest. Keeping it well under any reasonable server
	// limit avoids per-request size errors with large input trees.
	findMissingChunk = 1000

	// byteStreamThreshold is the heuristic boundary between "small enough to
	// batch with peers" and "big enough that ByteStream is worth its own RTT".
	// Blobs >= this size always go through ByteStream. Note that this is an
	// upper bound on what we'll batch *by policy*; the hard limit is the
	// upstream's advertised MaxBatchTotalSizeBytes (Executor.maxBatchSize),
	// which is enforced separately at the per-blob level — see usage sites.
	byteStreamThreshold = 2 * 1024 * 1024

	// byteStreamChunkSize is the payload size of each Read/Write request.
	// 1 MiB stays comfortably under the 4 MiB gRPC default and under the
	// 16 MiB limit we configure on the channel.
	byteStreamChunkSize = 1024 * 1024
)

// collectInputDigests returns every blob digest the upstream needs to run the
// given action: the Action proto, the Command proto, every Directory in the
// input tree, and every input file. The empty digest is filtered out — both
// REAPI and Kajiya treat it as virtually present.
func collectInputDigests(action *model.Action) []digest.Digest {
	seen := make(map[digest.Digest]struct{}, 64)
	out := make([]digest.Digest, 0, 64)
	add := func(d digest.Digest) {
		if d == digest.Empty {
			return
		}
		if _, ok := seen[d]; ok {
			return
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	add(action.ActionDigest)
	add(action.CommandDigest)
	// Walk every KajiyaDirectory in the input trie. KajiyaDirectory.Digest is
	// the digest of the Directory proto blob; KajiyaFile.Digest is the digest
	// of the file content blob. Both must be present upstream.
	it := action.InputTrie.Root().Iterator()
	for {
		_, kd, ok := it.Next()
		if !ok {
			break
		}
		add(kd.Digest)
		for _, f := range kd.Files {
			add(f.Digest)
		}
	}
	return out
}

// findMissing asks the upstream which of `digests` are absent. Sends in
// chunks of findMissingChunk to stay under request-size limits.
func (e *Executor) findMissing(ctx context.Context, digests []digest.Digest) ([]digest.Digest, error) {
	var missing []digest.Digest
	for start := 0; start < len(digests); start += findMissingChunk {
		end := min(start+findMissingChunk, len(digests))
		req := &repb.FindMissingBlobsRequest{
			InstanceName: e.instanceName,
			BlobDigests:  toProtoDigests(digests[start:end]),
		}
		resp, err := e.casClient.FindMissingBlobs(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("FindMissingBlobs: %w", err)
		}
		for _, pd := range resp.MissingBlobDigests {
			d, err := digest.NewFromProto(pd)
			if err != nil {
				return nil, fmt.Errorf("FindMissingBlobs returned invalid digest: %w", err)
			}
			missing = append(missing, d)
		}
	}
	return missing, nil
}

// upload sends every blob in `digests` to the upstream CAS. Blobs >=
// byteStreamThreshold go through ByteStream; smaller blobs are bin-packed
// into BatchUpdateBlobs requests bounded by Executor.maxBatchSize.
func (e *Executor) upload(ctx context.Context, digests []digest.Digest) error {
	var smallBatch []digest.Digest
	var smallBatchSize int64
	flush := func() error {
		if len(smallBatch) == 0 {
			return nil
		}
		err := e.uploadBatch(ctx, smallBatch)
		smallBatch = smallBatch[:0]
		smallBatchSize = 0
		return err
	}
	for _, d := range digests {
		// Anything past byteStreamThreshold goes via ByteStream by policy;
		// anything bigger than the upstream's batch limit MUST go via
		// ByteStream because BatchUpdateBlobs would reject it. The second
		// condition matters when GetCapabilities advertises a tighter
		// MaxBatchTotalSizeBytes (e.g. < byteStreamThreshold).
		if d.Size >= byteStreamThreshold || d.Size > e.maxBatchSize {
			if err := flush(); err != nil {
				return err
			}
			if err := e.uploadByteStream(ctx, d); err != nil {
				return err
			}
			continue
		}
		// Pack small blobs until adding this one would exceed the batch limit.
		// We use d.Size as a proxy for proto-encoded size; the true encoded
		// size is slightly larger but maxBatchSize already leaves headroom.
		if smallBatchSize+d.Size > e.maxBatchSize && len(smallBatch) > 0 {
			if err := flush(); err != nil {
				return err
			}
		}
		smallBatch = append(smallBatch, d)
		smallBatchSize += d.Size
	}
	return flush()
}

// uploadBatch sends a single BatchUpdateBlobs request with all of `batch`.
// Reads each blob from the local CAS and reports any per-blob failures
// returned in the response.
func (e *Executor) uploadBatch(ctx context.Context, batch []digest.Digest) error {
	reqs := make([]*repb.BatchUpdateBlobsRequest_Request, 0, len(batch))
	for _, d := range batch {
		data, err := e.cas.Get(d)
		if err != nil {
			return fmt.Errorf("read local blob %s for upload: %w", d, err)
		}
		reqs = append(reqs, &repb.BatchUpdateBlobsRequest_Request{
			Digest: d.ToProto(),
			Data:   data,
		})
	}
	resp, err := e.casClient.BatchUpdateBlobs(ctx, &repb.BatchUpdateBlobsRequest{
		InstanceName: e.instanceName,
		Requests:     reqs,
	})
	if err != nil {
		return fmt.Errorf("BatchUpdateBlobs: %w", err)
	}
	for _, r := range resp.Responses {
		if r.Status == nil || codes.Code(r.Status.Code) == codes.OK {
			continue
		}
		return fmt.Errorf("BatchUpdateBlobs blob %s/%d: %s",
			r.Digest.GetHash(), r.Digest.GetSizeBytes(), r.Status.Message)
	}
	return nil
}

// uploadByteStream streams a single blob to the upstream CAS via
// ByteStream.Write. The resource name format is mandated by REAPI:
//
//	{instance_name}/uploads/{uuid}/blobs/{hash}/{size}
//
// (or just `uploads/...` if instance_name is empty).
func (e *Executor) uploadByteStream(ctx context.Context, d digest.Digest) error {
	rc, err := e.cas.Open(d, 0, 0)
	if err != nil {
		return fmt.Errorf("open local blob %s for ByteStream upload: %w", d, err)
	}
	defer rc.Close()

	stream, err := e.bsClient.Write(ctx)
	if err != nil {
		return fmt.Errorf("ByteStream.Write open: %w", err)
	}

	resourceName := uploadResourceName(e.instanceName, d)
	buf := make([]byte, byteStreamChunkSize)
	var sent int64
	for {
		n, readErr := io.ReadFull(rc, buf)
		// io.ReadFull returns ErrUnexpectedEOF on the final partial chunk,
		// which is fine — we just want everything that was read.
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return fmt.Errorf("read local blob %s: %w", d, readErr)
		}
		req := &bspb.WriteRequest{
			WriteOffset: sent,
			FinishWrite: sent+int64(n) >= d.Size,
			Data:        buf[:n],
		}
		// resource_name is required on the first request and ignored on
		// subsequent ones (REAPI spec).
		if sent == 0 {
			req.ResourceName = resourceName
		}
		if err := stream.Send(req); err != nil {
			return fmt.Errorf("ByteStream.Write send (offset=%d): %w", sent, err)
		}
		sent += int64(n)
		if sent >= d.Size {
			break
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			// Source exhausted before digest size says it should be — local CAS is corrupt.
			return fmt.Errorf("local blob %s smaller than digest: read %d of %d", d, sent, d.Size)
		}
	}

	resp, err := stream.CloseAndRecv()
	if err != nil {
		// Some servers return AlreadyExists if the blob raced in via another
		// path between FindMissingBlobs and Write; that's a success for us.
		if status.Code(err) == codes.AlreadyExists {
			return nil
		}
		return fmt.Errorf("ByteStream.Write close: %w", err)
	}
	if resp.CommittedSize != d.Size {
		return fmt.Errorf("ByteStream.Write committed_size mismatch for %s: got %d, want %d",
			d, resp.CommittedSize, d.Size)
	}
	return nil
}

// uploadResourceName builds the REAPI ByteStream upload resource name.
//
//	{instance}/uploads/{uuid}/blobs/{hash}/{size}
func uploadResourceName(instance string, d digest.Digest) string {
	uid := uuid.NewString()
	parts := []string{"uploads", uid, "blobs", d.Hash, strconv.FormatInt(d.Size, 10)}
	if instance == "" {
		return path.Join(parts...)
	}
	return path.Join(append([]string{instance}, parts...)...)
}

// toProtoDigests converts a slice of internal digests to repb.Digest pointers.
func toProtoDigests(ds []digest.Digest) []*repb.Digest {
	out := make([]*repb.Digest, len(ds))
	for i, d := range ds {
		out[i] = d.ToProto()
	}
	return out
}
