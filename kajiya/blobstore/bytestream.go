// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/kajiya/digest"
	srvcfg "go.chromium.org/build/kajiya/server"
)

const (
	// The maximum chunk size to write back to the client in Send calls.
	maxChunkSize int = 2 * 1024 * 1024

	// partialUploadTTL is how long an interrupted Write may sit idle in
	// {dataDir}/tmp before the sweeper drops it. Generous enough to cover
	// realistic client retries (DNS / TCP / HTTP/2 reconnect timers all
	// fire well within an hour) and tight enough that a forgotten upload
	// doesn't pin disk indefinitely.
	partialUploadTTL = 1 * time.Hour

	// partialUploadSweepInterval controls how often we walk the partial
	// upload table. Every five minutes is plenty: TTL is on the order of
	// an hour, so worst-case lifetime overshoot is the sweep interval.
	partialUploadSweepInterval = 5 * time.Minute
)

// partialUpload tracks the state of a single ByteStream.Write that has
// been interrupted before finish_write. The actual bytes live in a
// staging file under {cas.tmpDir}/{uploadID} (managed by UploadWriter);
// this struct is the in-memory index entry that lets a future
// QueryWriteStatus or Write(write_offset > 0) RPC find them again.
//
// inUse is true while a stream owns the entry (writing to the staging
// file). Concurrent Write streams against the same uploadID are
// rejected — the spec is silent on what to do but Buildbarn and
// Buildfarm both treat it as a client error, which is what we do too.
type partialUpload struct {
	mu sync.Mutex

	uploadID       uuid.UUID
	expectedDigest digest.Digest
	compressor     repb.Compressor_Value
	committedSize  int64     // on-wire bytes safely on disk
	lastTouched    time.Time // for the idle sweeper
	inUse          bool
}

// parseBlobSuffix parses a slice that begins with either "blobs" or
// "compressed-blobs" and returns the validated Digest, the compressor, and
// the number of leading fields it consumed (3 for blobs, 4 for
// compressed-blobs). Trailing fields are not inspected — callers that need
// to enforce or allow trailing metadata (the read RPC forbids it; the write
// RPC tolerates it) decide based on the consumed count.
//
// The returned error is already a gRPC status with codes.InvalidArgument.
func parseBlobSuffix(fields []string) (digest.Digest, repb.Compressor_Value, int, error) {
	var d digest.Digest
	var c repb.Compressor_Value

	if len(fields) == 0 {
		return d, c, 0, status.Error(codes.InvalidArgument, "missing blobs/compressed-blobs section")
	}

	var hash, sizeField string
	var consumed int
	switch fields[0] {
	case "blobs":
		if len(fields) < 3 {
			return d, c, 0, status.Errorf(codes.InvalidArgument, "blobs section needs hash and size, got %d fields", len(fields))
		}
		c = repb.Compressor_IDENTITY
		hash = fields[1]
		sizeField = fields[2]
		consumed = 3
	case "compressed-blobs":
		if len(fields) < 4 {
			return d, c, 0, status.Errorf(codes.InvalidArgument, "compressed-blobs section needs compressor, hash and size, got %d fields", len(fields))
		}
		if fields[1] != "zstd" {
			return d, c, 0, status.Errorf(codes.InvalidArgument, "invalid compressor type, only \"zstd\" is supported: %q", fields[1])
		}
		c = repb.Compressor_ZSTD
		hash = fields[2]
		sizeField = fields[3]
		consumed = 4
	default:
		return d, c, 0, status.Errorf(codes.InvalidArgument, "expected \"blobs\" or \"compressed-blobs\", got %q", fields[0])
	}

	size, err := strconv.ParseInt(sizeField, 10, 64)
	if err != nil {
		return d, c, 0, status.Errorf(codes.InvalidArgument, "size must be an integer: %s", sizeField)
	}
	if size < 0 {
		return d, c, 0, status.Errorf(codes.InvalidArgument, "size must be non-negative: %d", size)
	}
	d, err = digest.New(hash, size)
	if err != nil {
		return d, c, 0, status.Errorf(codes.InvalidArgument, "hash is not a valid digest: %s => %s", hash, err)
	}

	return d, c, consumed, nil
}

// parseReadResource parses a ReadRequest.ResourceName and returns the
// validated Digest and the compressor. The grammar is:
//
//	{instance_name}/blobs/{hash}/{size}
//	{instance_name}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}
//
// Trailing fields after the size are not allowed for reads.
func parseReadResource(name string) (digest.Digest, repb.Compressor_Value, error) {
	var d digest.Digest
	var c repb.Compressor_Value

	fields := strings.Split(name, "/")

	// Strip any parts before "blobs"/"compressed-blobs", as they'll belong to an instance name.
	for i := range fields {
		if fields[i] == "blobs" || fields[i] == "compressed-blobs" {
			fields = fields[i:]
			break
		}
	}

	d, c, consumed, err := parseBlobSuffix(fields)
	if err != nil {
		return d, c, status.Errorf(codes.InvalidArgument, "invalid resource name %q, expected {instance_name}/blobs/{hash}/{size} or {instance_name}/compressed-blobs/{compressor}/{hash}/{size}: %s", name, errMessage(err))
	}
	if consumed != len(fields) {
		return d, c, status.Errorf(codes.InvalidArgument, "invalid resource name %q, unexpected trailing fields after digest", name)
	}
	return d, c, nil
}

// parseWriteResource parses a WriteRequest.ResourceName and returns the
// validated Digest, upload ID, and compressor. The grammar is:
//
//	{instance_name}/uploads/{uuid}/blobs/{hash}/{size}[/{optionalmetadata}]
//	{instance_name}/uploads/{uuid}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}[/{optionalmetadata}]
//
// Trailing fields after the size are tolerated and ignored: the REAPI spec
// reserves them for client-supplied diagnostic metadata.
func parseWriteResource(name string) (digest.Digest, uuid.UUID, repb.Compressor_Value, error) {
	var d digest.Digest
	var u uuid.UUID
	var c repb.Compressor_Value

	if name == "" {
		return d, u, c, status.Error(codes.InvalidArgument, "resource name is empty")
	}

	fields := strings.Split(name, "/")

	// Strip any parts before "uploads", as they'll belong to an instance name.
	for i := range fields {
		if fields[i] == "uploads" {
			fields = fields[i:]
			break
		}
	}

	if len(fields) < 3 || fields[0] != "uploads" {
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name %q, expected {instance_name}/uploads/{uuid}/blobs/{hash}/{size}[/{metadata}] or .../compressed-blobs/{compressor}/{hash}/{size}[/{metadata}]", name)
	}
	u, err := uuid.Parse(fields[1])
	if err != nil {
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name %q, second component is not a UUID: %s", name, fields[1])
	}

	d, c, _, err = parseBlobSuffix(fields[2:])
	if err != nil {
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name %q: %s", name, errMessage(err))
	}
	return d, u, c, nil
}

// errMessage extracts the human-readable message from a gRPC status error,
// falling back to err.Error() for non-status errors. Used when wrapping a
// helper's status error inside a richer outer status.
func errMessage(err error) string {
	if st, ok := status.FromError(err); ok {
		return st.Message()
	}
	return err.Error()
}

// readResponseWriter sends bytes written to it to the client by wrapping them in ByteStream.ReadResponse messages.
type readResponseWriter struct {
	rs bspb.ByteStream_ReadServer
}

// Write sends the provided byte slice to the client wrapped in one or more ByteStream.ReadResponse messages.
func (r *readResponseWriter) Write(p []byte) (n int, err error) {
	for len(p) > 0 {
		chunkSize := min(len(p), maxChunkSize)
		if err := r.rs.Send(&bspb.ReadResponse{
			Data: p[:chunkSize],
		}); err != nil {
			return n, status.Errorf(codes.Internal, "failed to send data to client: %v", err)
		}
		n += chunkSize
		p = p[chunkSize:]
	}
	return n, nil
}

// Read implements the ByteStream.Read RPC.
func (s *Service) Read(request *bspb.ReadRequest, server bspb.ByteStream_ReadServer) (err error) {
	defer func() {
		if err != nil {
			slog.Error("Read", "resource", request.ResourceName, "error", err)
		} else {
			slog.Info("Read", "resource", request.ResourceName)
		}
	}()

	d, c, err := parseReadResource(request.ResourceName)
	if err != nil {
		return err
	}

	if c != repb.Compressor_IDENTITY && c != repb.Compressor_ZSTD {
		return status.Error(codes.InvalidArgument, "unsupported compression algorithm")
	}
	shouldCompress := c == repb.Compressor_ZSTD

	// A `read_offset` that is negative or greater than the size of the resource
	// will cause an `OUT_OF_RANGE` error.
	if request.ReadOffset < 0 {
		return status.Error(codes.OutOfRange, "offset is negative")
	}
	if request.ReadOffset > d.Size {
		return status.Error(codes.OutOfRange, "offset is greater than the size of the file")
	}
	if shouldCompress && request.ReadLimit != 0 {
		return status.Error(codes.OutOfRange, "limit must be zero when reading compressed blob")
	}

	// In simulate mode, refuse reads of blobs not virtually present for this
	// invocation, even if the on-disk CAS has them.
	if s.vp != nil && !s.vp.Has(srvcfg.InvocationID(server.Context()), d) {
		return status.Errorf(codes.NotFound, "blob not found: %s", d)
	}

	// Open the file and seek to the offset.
	f, err := s.cas.Open(d, request.ReadOffset, request.ReadLimit)
	if err != nil {
		var mbe *MissingBlobsError
		if errors.As(err, &mbe) {
			return status.Errorf(codes.NotFound, "blob not found: %v", err)
		}
		return status.Errorf(codes.Internal, "failed to open file: %v", err)
	}
	defer func() {
		if e := f.Close(); e != nil && err == nil {
			err = status.Errorf(codes.Internal, "failed to close file: %v", err)
		}
	}()

	rrw := &readResponseWriter{rs: server}

	bufw := s.bufWriterPool.Get().(*bufio.Writer)
	bufw.Reset(rrw)
	defer func() {
		if e := bufw.Flush(); e != nil && err == nil {
			err = status.Errorf(codes.Internal, "failed to flush buffer: %v", err)
		}
		bufw.Reset(nil)
		s.bufWriterPool.Put(bufw)
	}()

	var dst io.Writer = bufw
	if shouldCompress {
		encoder := s.encoderPool.Get().(*zstd.Encoder)
		encoder.Reset(bufw)
		defer func() {
			if e := encoder.Close(); e != nil && err == nil {
				err = status.Errorf(codes.Internal, "failed to close encoder: %v", err)
			}
			s.encoderPool.Put(encoder)
		}()
		dst = encoder
	}

	if _, err := io.Copy(dst, f); err != nil {
		return status.Errorf(codes.Internal, "failed to copy data: %v", err)
	}

	return nil
}

// writeRequestReader reads the bytes uploaded by a client over multiple WriteRequest messages during a ByteStream.Write
// RPC as a continuous stream.
type writeRequestReader struct {
	ws bspb.ByteStream_WriteServer

	buf            []byte
	resName        string
	expectedDigest digest.Digest
	uploadID       uuid.UUID
	compressor     repb.Compressor_Value
	writeOffset    int64
	finishWrite    bool
}

// initialWriteOffset is the write_offset advertised on the stream's first
// chunk: 0 for a fresh upload, or the partial's committedSize for a
// resumed upload. It's distinct from r.writeOffset (which tracks the
// next-expected offset and advances as bytes are accepted).
type initialWriteOffset = int64

func (s *Service) newWriteRequestReader(ws bspb.ByteStream_WriteServer) (*writeRequestReader, initialWriteOffset, error) {
	req, err := ws.Recv()
	if err != nil {
		return nil, 0, status.Errorf(codes.Internal, "failed to receive initial request from client: %v", err)
	}

	r := writeRequestReader{
		ws:          ws,
		buf:         req.Data,
		resName:     req.ResourceName,
		writeOffset: req.WriteOffset,
		finishWrite: req.FinishWrite,
	}

	r.expectedDigest, r.uploadID, r.compressor, err = parseWriteResource(r.resName)
	if err != nil {
		return nil, 0, err
	}
	if r.writeOffset < 0 {
		return nil, 0, status.Error(codes.InvalidArgument, "write_offset must be non-negative")
	}
	if r.compressor != repb.Compressor_IDENTITY && r.compressor != repb.Compressor_ZSTD {
		return nil, 0, status.Error(codes.InvalidArgument, "unsupported compression algorithm")
	}

	startOffset := r.writeOffset
	r.writeOffset += int64(len(req.Data))

	return &r, startOffset, nil
}

func (r *writeRequestReader) recv() ([]byte, error) {
	// Receive the next request from the client.
	req, err := r.ws.Recv()
	if err != nil {
		if errors.Is(err, io.EOF) {
			if r.finishWrite {
				return nil, io.EOF
			}
			return nil, io.ErrUnexpectedEOF
		}
		return nil, status.Errorf(codes.Internal, "failed to receive request from client: %v", err)
	}

	if req.ResourceName != "" && req.ResourceName != r.resName {
		return nil, status.Errorf(codes.InvalidArgument, "cannot change resource name during upload (%v => %v)", r.resName, req.ResourceName)
	}

	if r.finishWrite {
		return nil, status.Error(codes.InvalidArgument, "cannot write more data, last request already set finish_write=true")
	}
	r.finishWrite = req.FinishWrite

	if req.WriteOffset != r.writeOffset {
		return nil, status.Errorf(codes.InvalidArgument, "wrong write_offset: got %d, expected %d", req.WriteOffset, r.writeOffset)
	}
	r.writeOffset += int64(len(req.Data))

	return req.Data, nil
}

// Read reads bytes uploaded by the client during the ByteStream.Write RPC.
// Returns the number of bytes read and any error encountered, io.EOF if the upload is complete or io.ErrUnexpectedEOF
// if the client disconnected before the upload was complete.
func (r *writeRequestReader) Read(p []byte) (n int, err error) {
	// If we still have data from a previous request, use it up first.
	if len(r.buf) > 0 {
		n = copy(p, r.buf)
		r.buf = r.buf[n:]
		return n, nil
	}

	// Receive the next request from the client.
	if r.buf, err = r.recv(); err != nil {
		return 0, err
	}
	return r.Read(p)
}

func (r *writeRequestReader) WriteTo(w io.Writer) (n int64, err error) {
	for {
		if len(r.buf) > 0 {
			nw, err := w.Write(r.buf)
			n += int64(nw)
			if err != nil {
				if errors.Is(err, ErrBlobExists) {
					return n, ErrBlobExists
				}
				return n, status.Errorf(codes.Internal, "failed to write data: %v", err)
			}
		}

		r.buf, err = r.recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return n, nil
			}
			return n, err
		}
	}
}

// Write implements the ByteStream.Write RPC.
//
// The handler is structured around three states the client can put us in:
//
//  1. Fresh upload (write_offset == 0, no partial entry): create a
//     staging file and a partial entry, stream bytes in, finalise.
//  2. Restart from scratch (write_offset == 0, partial entry exists):
//     truncate the staging file, reset the partial, stream bytes in.
//  3. Resume (write_offset > 0): look up the partial entry, validate
//     that resource name + write_offset match the recorded state,
//     reopen the staging file for append, stream bytes in.
//
// In all cases, if finish_write was set on a request, Close() the writer
// and remove the partial entry on success. If the stream ends without
// finish_write (client cancel, network drop), Pause() the writer to
// keep the staging file on disk, mark the partial idle, and let the
// sweeper time it out.
func (s *Service) Write(server bspb.ByteStream_WriteServer) (err error) {
	req, startOffset, err := s.newWriteRequestReader(server)
	if err != nil {
		slog.Error("Write", "error", err)
		return err
	}
	defer func() {
		if err != nil {
			slog.Error("Write", "resource", req.resName, "error", err)
		} else {
			slog.Info("Write", "resource", req.resName)
		}
	}()

	// noteUploadSuccess records every code path where a Write RPC ends with
	// "the server now considers this digest uploaded by this client", which
	// includes the discard-sink path, the normal-finish path, and both
	// blobAlreadyExists paths (acquirePartial saw the blob on disk; or a
	// concurrent upload finalised first). The dedupe checker fires from a
	// single place so we don't miss a branch.
	uploadAccepted := false
	defer func() {
		if !uploadAccepted || s.dc == nil {
			return
		}
		invID := srvcfg.InvocationID(server.Context())
		if !s.dc.NoteUpload(invID, req.expectedDigest) {
			slog.Error("strict dedupe: ByteStream Write uploaded same blob twice", "digest", req.expectedDigest, "tool_invocation_id", invID)
		}
	}()

	// In --simulate_empty_cas mode, if we already have the blob on disk we
	// must accept the upload anyway (the client thinks the CAS is empty)
	// but skip the staging-file write — the blob is already persisted, and
	// we're only here to give the client a realistic upload experience.
	// Resuming such an upload mid-stream isn't supported; clients reconnect
	// by issuing a fresh Write, which is fine for benchmarking workloads.
	if s.vp != nil && startOffset == 0 && s.cas.Has(req.expectedDigest) {
		if err := s.discardUpload(req); err != nil {
			return err
		}
		s.vp.MarkPresent(srvcfg.InvocationID(server.Context()), req.expectedDigest)
		uploadAccepted = true
		return server.SendAndClose(&bspb.WriteResponse{
			CommittedSize: req.expectedDigest.Size,
		})
	}

	// Acquire (or create) the partial entry and an UploadWriter pointing at
	// the staging file. acquirePartial enforces single-writer semantics:
	// only one stream may hold a partial at a time.
	partial, uw, err := s.acquirePartial(req.expectedDigest, req.uploadID, req.compressor, startOffset)
	if err != nil {
		// ErrBlobExists is signalled via a normal WriteResponse, not an error.
		if errors.Is(err, ErrBlobExists) {
			uploadAccepted = true
			return server.SendAndClose(blobAlreadyExists(req.expectedDigest, req.compressor))
		}
		return err
	}

	// If we leave the function before finish_write, Pause() the writer so
	// the staging file survives for a future resume; only on a clean
	// finish do we Close+Adopt and remove the partial entry. The defer
	// runs in all paths (success + every error).
	finished := false
	defer func() {
		// Always release the partial mutex so another stream can pick up
		// where this one left off.
		s.releasePartial(partial, uw, finished)
	}()

	// Account for bytes that arrived in the initial request: those were
	// folded into req.buf by newWriteRequestReader but haven't been sent
	// to the writer yet. We track committedSize by reading uw.Size()
	// after each WriteTo, so this is just bookkeeping.

	if _, werr := req.WriteTo(uw); werr != nil {
		if errors.Is(werr, ErrBlobExists) {
			// A concurrent finished upload won the race. Treat as success.
			finished = true
			uploadAccepted = true
			return server.SendAndClose(blobAlreadyExists(req.expectedDigest, req.compressor))
		}
		// A WriteTooLargeError on IDENTITY is a client bug → InvalidArgument.
		var tle *UploadTooLargeError
		if errors.As(werr, &tle) {
			return status.Error(codes.InvalidArgument, werr.Error())
		}
		// Stream-level errors (client disconnect mid-stream) leave the
		// partial in place; they are not a server failure to log loudly.
		if errors.Is(werr, io.ErrUnexpectedEOF) {
			return status.Error(codes.Canceled, "upload stream closed before finish_write")
		}
		return status.Errorf(codes.Internal, "write during upload failed: %v", werr)
	}

	// WriteTo only returns nil on the io.EOF path inside recv(), which
	// requires finish_write == true; so finalise the upload now.
	if err := uw.Close(); err != nil {
		var dme *DigestMismatchError
		if errors.As(err, &dme) {
			return status.Error(codes.InvalidArgument, err.Error())
		}
		return status.Errorf(codes.Internal, "upload failed: %v", err)
	}
	finished = true
	uploadAccepted = true

	if s.vp != nil {
		s.vp.MarkPresent(srvcfg.InvocationID(server.Context()), req.expectedDigest)
	}

	return server.SendAndClose(&bspb.WriteResponse{
		CommittedSize: req.expectedDigest.Size,
	})
}

// discardUpload reads the entire ByteStream.Write stream into a hashing
// discard sink (decompressing on the fly for ZSTD), validates the digest, and
// returns nil on success or a gRPC status error suitable for returning
// directly from the Write handler. Used by --simulate_empty_cas to accept
// uploads of blobs we already have on disk without writing them again.
func (s *Service) discardUpload(req *writeRequestReader) error {
	hasher := sha256.New()

	// IDENTITY: hash incoming bytes directly. ZSTD: decompress through the
	// pooled decoder, then hash. We rely on writeRequestReader implementing
	// io.Reader so the decoder can pull bytes through the request stream
	// just like a real upload would.
	var src io.Reader = req
	if req.compressor == repb.Compressor_ZSTD {
		decoder := s.decoderPool.Get().(*zstd.Decoder)
		defer s.decoderPool.Put(decoder)
		if err := decoder.Reset(req); err != nil {
			return status.Errorf(codes.InvalidArgument, "failed to initialise zstd decoder: %v", err)
		}
		// Reset(nil) at defer time tells the pooled decoder to drop its
		// reference to req so it isn't pinned past the RPC.
		defer func() { _ = decoder.Reset(nil) }()
		src = decoder
	}

	n, err := io.Copy(hasher, src)
	if err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return status.Error(codes.Canceled, "upload stream closed before finish_write")
		}
		return status.Errorf(codes.Internal, "discard-sink read failed: %v", err)
	}
	if n != req.expectedDigest.Size {
		return status.Error(codes.InvalidArgument, (&UploadTooLargeError{Actual: n, Expected: req.expectedDigest.Size}).Error())
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != req.expectedDigest.Hash {
		return status.Error(codes.InvalidArgument, (&DigestMismatchError{
			Actual:   digest.Digest{Hash: got, Size: n},
			Expected: req.expectedDigest,
		}).Error())
	}
	return nil
}

// acquirePartial returns the partialUpload for uploadID along with an
// UploadWriter pointing at its staging file. It enforces three rules:
//
//   - Exactly one stream owns a partial at a time. Concurrent acquisitions
//     fail fast with FailedPrecondition.
//   - Resumed streams (startOffset > 0) must match the recorded
//     resource-name fields and the staging file's current size.
//   - A startOffset == 0 against an existing partial truncates it (the
//     client is starting over).
//
// On success the partial.mu lock is held by the returned partial; the
// caller must invoke releasePartial when done.
func (s *Service) acquirePartial(expected digest.Digest, uploadID uuid.UUID, compressor repb.Compressor_Value, startOffset int64) (*partialUpload, *UploadWriter, error) {
	s.partialsMu.Lock()
	p, found := s.partials[uploadID]
	if !found {
		// New entry. We must hold partialsMu while inserting, but we
		// also want to grab p.mu before another goroutine sees it; the
		// simplest order is "create, lock, insert".
		if startOffset != 0 {
			s.partialsMu.Unlock()
			return nil, nil, status.Error(codes.NotFound, "no in-flight upload found for this uploadID")
		}
		uw, err := s.cas.NewUploadWriter(expected, uploadID, compressor)
		if err != nil {
			s.partialsMu.Unlock()
			if errors.Is(err, ErrBlobExists) {
				return nil, nil, ErrBlobExists
			}
			if errors.Is(err, fs.ErrExist) {
				// Stale staging file from a previous run that
				// somehow survived startup wipe? Shouldn't happen,
				// but a useful diagnostic if it does.
				return nil, nil, status.Error(codes.AlreadyExists, "stale staging file for this uploadID; retry with a new uploadID")
			}
			return nil, nil, status.Errorf(codes.Internal, "could not create staging file: %v", err)
		}
		p = &partialUpload{
			uploadID:       uploadID,
			expectedDigest: expected,
			compressor:     compressor,
			lastTouched:    s.now(),
			inUse:          true,
		}
		p.mu.Lock()
		s.partials[uploadID] = p
		s.partialsMu.Unlock()
		return p, uw, nil
	}
	if p.inUse {
		s.partialsMu.Unlock()
		return nil, nil, status.Error(codes.FailedPrecondition, "another upload stream is already writing to this uploadID")
	}
	p.inUse = true
	s.partialsMu.Unlock()

	// We hold the slot via inUse=true; lock p.mu to keep state mutations
	// atomic with respect to QueryWriteStatus.
	p.mu.Lock()

	// Validate that the resumed stream's parameters match what we recorded.
	if p.expectedDigest != expected {
		p.inUse = false
		p.mu.Unlock()
		return nil, nil, status.Errorf(codes.InvalidArgument,
			"resource-name digest %s does not match the digest %s recorded for this uploadID",
			expected, p.expectedDigest)
	}
	if p.compressor != compressor {
		p.inUse = false
		p.mu.Unlock()
		return nil, nil, status.Errorf(codes.InvalidArgument,
			"resource-name compressor %v does not match the compressor %v recorded for this uploadID",
			compressor, p.compressor)
	}

	if startOffset == 0 {
		// Client wants to restart this upload from scratch. Reopen the
		// staging file, truncate it, and reset committedSize.
		uw, err := s.cas.OpenUploadWriter(expected, uploadID, compressor, p.committedSize)
		if err != nil {
			p.inUse = false
			p.mu.Unlock()
			if errors.Is(err, ErrBlobExists) {
				return nil, nil, ErrBlobExists
			}
			return nil, nil, status.Errorf(codes.Internal, "could not reopen staging file: %v", err)
		}
		if err := uw.Truncate(); err != nil {
			_ = uw.Discard()
			p.inUse = false
			p.mu.Unlock()
			return nil, nil, status.Errorf(codes.Internal, "could not truncate staging file: %v", err)
		}
		p.committedSize = 0
		p.lastTouched = s.now()
		return p, uw, nil
	}

	if startOffset != p.committedSize {
		p.inUse = false
		p.mu.Unlock()
		return nil, nil, status.Errorf(codes.OutOfRange,
			"write_offset %d does not match committed_size %d", startOffset, p.committedSize)
	}

	uw, err := s.cas.OpenUploadWriter(expected, uploadID, compressor, p.committedSize)
	if err != nil {
		p.inUse = false
		p.mu.Unlock()
		if errors.Is(err, ErrBlobExists) {
			return nil, nil, ErrBlobExists
		}
		return nil, nil, status.Errorf(codes.Internal, "could not reopen staging file: %v", err)
	}
	p.lastTouched = s.now()
	return p, uw, nil
}

// releasePartial finalises the partial-upload bookkeeping for the stream
// owning p. On success (the upload finished cleanly via uw.Close()) we
// drop the entry. Otherwise we Pause() the writer to keep the staging
// file on disk, update committedSize from whatever the writer accepted,
// and let the sweeper time the entry out if no resume comes.
func (s *Service) releasePartial(p *partialUpload, uw *UploadWriter, finished bool) {
	defer func() {
		// p.mu is locked on entry (held by the Write goroutine).
		p.inUse = false
		p.mu.Unlock()
	}()

	if finished {
		s.partialsMu.Lock()
		delete(s.partials, p.uploadID)
		s.partialsMu.Unlock()
		return
	}

	// Stream ended without finish_write: pause the writer (keeps the
	// staging file on disk, closes the file handle) and remember the
	// new committed size so a resume can pick up where this stream
	// left off.
	if uw != nil {
		size, err := uw.Pause()
		if err != nil {
			slog.Warn("failed to pause upload writer; partial may be stale",
				"upload_id", p.uploadID, "error", err)
		}
		p.committedSize = size
		p.lastTouched = s.now()
	}
}

// runSweeper drops partial-upload entries that have gone idle for longer
// than partialUploadTTL, removing their staging files. The goroutine
// exits when ctx is cancelled, so callers control its lifetime.
func (s *Service) runSweeper(ctx context.Context) {
	t := time.NewTicker(partialUploadSweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweep()
		}
	}
}

// sweep walks the partial-upload table and evicts idle entries. Active
// uploads (inUse == true) are skipped — they're owned by a live stream
// and the stream's release path will refresh lastTouched.
func (s *Service) sweep() {
	now := s.now()
	cutoff := now.Add(-partialUploadTTL)

	type expired struct {
		id   uuid.UUID
		path string
	}
	var toRemove []expired

	s.partialsMu.Lock()
	for id, p := range s.partials {
		// Try-lock: skip entries that a stream currently holds.
		if !p.mu.TryLock() {
			continue
		}
		if p.inUse {
			p.mu.Unlock()
			continue
		}
		if !p.lastTouched.Before(cutoff) {
			p.mu.Unlock()
			continue
		}
		// Eligible for removal. Drop it from the map under partialsMu
		// so QueryWriteStatus sees the eviction immediately.
		delete(s.partials, id)
		p.mu.Unlock()
		toRemove = append(toRemove, expired{id, s.cas.stagingPath(id)})
	}
	s.partialsMu.Unlock()

	// Removing the file is a syscall; do it outside any locks.
	for _, e := range toRemove {
		if err := os.Remove(e.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("sweeper failed to remove staging file", "upload_id", e.id, "error", err)
		}
	}
	if len(toRemove) > 0 {
		slog.Info("sweeper evicted idle uploads", "count", len(toRemove))
	}
}

func blobAlreadyExists(d digest.Digest, compressor repb.Compressor_Value) *bspb.WriteResponse {
	// "The request will terminate immediately without error, and with a response whose `committed_size` is the
	// value `-1` if this is a compressed upload, or with the full size of the uploaded file if this is an
	// uncompressed upload (regardless of how much data was transmitted by the client)"
	// https://github.com/bazelbuild/remote-apis/blob/v2.3.0/build/bazel/remote/execution/v2/remote_execution.proto#L256-L265
	size := d.Size
	if compressor != repb.Compressor_IDENTITY {
		size = -1
	}
	return &bspb.WriteResponse{
		CommittedSize: size,
	}
}

// QueryWriteStatus implements the ByteStream.QueryWriteStatus RPC.
//
// REAPI clients call this to recover from a transient stream failure: the
// returned committed_size tells them where the next Write should set
// write_offset. Three states are possible:
//
//  1. The blob is already in the CAS (someone finished an upload of the
//     same digest). Report complete = true and the canonical size.
//  2. We have a paused partial-upload entry for this uploadID. Report
//     its committed_size and complete = false.
//  3. Otherwise: we have nothing on file. Report committed_size = 0 and
//     complete = false; the client will start over from offset zero.
func (s *Service) QueryWriteStatus(ctx context.Context, request *bspb.QueryWriteStatusRequest) (resp *bspb.QueryWriteStatusResponse, err error) {
	defer func() {
		if err != nil {
			slog.Error("QueryWriteStatus", "resource", request.ResourceName, "error", err)
		} else {
			slog.Info("QueryWriteStatus", "resource", request.ResourceName)
		}
	}()

	d, uploadID, _, err := parseWriteResource(request.ResourceName)
	if err != nil {
		return nil, err
	}

	if s.cas.Has(d) {
		return &bspb.QueryWriteStatusResponse{
			CommittedSize: d.Size,
			Complete:      true,
		}, nil
	}

	s.partialsMu.Lock()
	p, ok := s.partials[uploadID]
	s.partialsMu.Unlock()
	if ok {
		p.mu.Lock()
		size := p.committedSize
		p.mu.Unlock()
		return &bspb.QueryWriteStatusResponse{
			CommittedSize: size,
			Complete:      false,
		}, nil
	}

	return &bspb.QueryWriteStatusResponse{
		CommittedSize: 0,
		Complete:      false,
	}, nil
}
