// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package blobstore implements the REAPI ContentAddressableStorage and ByteStream services.
package blobstore

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/server"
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

// Service implements the REAPI ContentAddressableStorage and ByteStream services.
type Service struct {
	repb.UnimplementedContentAddressableStorageServer
	bspb.UnimplementedByteStreamServer

	cas *ContentAddressableStorage

	config server.Config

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
// cancelled.
func newService(ctx context.Context, cas *ContentAddressableStorage, cfg server.Config) *Service {
	service := &Service{
		cas:      cas,
		config:   cfg,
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
// server shuts down to avoid leaking the goroutine.
func Register(ctx context.Context, s *grpc.Server, cas *ContentAddressableStorage, cfg server.Config) {
	service := newService(ctx, cas, cfg)
	bspb.RegisterByteStreamServer(s, service)
	repb.RegisterContentAddressableStorageServer(s, service)
}

// parseReadResource parses a ReadRequest.ResourceName and returns the validated Digest and the
// compressor. There is a difference on the resource name form between uncompressed data and
// compressed data. For uncompressed data, it is in the following form:
//
// `{instance_name}/blobs/{hash}/{size}`
//
// For compressed data, it is in the following form:
//
// `{instance_name}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}`
func parseReadResource(name string) (digest.Digest, repb.Compressor_Value, error) {
	var d digest.Digest

	fields := strings.Split(name, "/")

	// Strip any parts before "blobs"/"compressed-blobs", as they'll belong to an instance name.
	for i := range fields {
		if fields[i] == "blobs" || fields[i] == "compressed-blobs" {
			fields = fields[i:]
			break
		}
	}

	var c repb.Compressor_Value
	var hash string
	var sizeField string
	switch fields[0] {
	case "blobs":
		if len(fields) != 3 {
			return d, c, status.Errorf(codes.InvalidArgument, "invalid resource name, must match format {instance_name}/blobs/{hash}/{size}: %s", name)
		}
		c = repb.Compressor_IDENTITY
		hash = fields[1]
		sizeField = fields[2]
	case "compressed-blobs":
		if len(fields) != 4 {
			return d, c, status.Errorf(codes.InvalidArgument, "invalid resource name, must match format {instance_name}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}: %s", name)
		}
		if fields[1] != "zstd" {
			return d, c, status.Errorf(codes.InvalidArgument, "invalid compressor type, only \"zstd\" is supported: %q", fields[1])
		}
		c = repb.Compressor_ZSTD
		hash = fields[2]
		sizeField = fields[3]
	default:
		return d, c, status.Errorf(codes.InvalidArgument, "invalid resource name, must match format {instance_name}/blobs/{hash}/{size} or {instance_name}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}: %s", name)
	}

	size, err := strconv.ParseInt(sizeField, 10, 64)
	if err != nil {
		return d, c, status.Errorf(codes.InvalidArgument, "invalid resource name, size must be an integer: %s", sizeField)
	}
	if size < 0 {
		return d, c, status.Errorf(codes.InvalidArgument, "invalid resource name, size must be non-negative: %d", size)
	}
	d, err = digest.New(hash, size)
	if err != nil {
		return d, c, status.Errorf(codes.InvalidArgument, "invalid resource name, hash is not a valid digest: %s => %s", hash, err)
	}

	return d, c, nil
}

// parseWriteResource parses a WriteRequest.ResourceName and returns the validated Digest and upload ID and compressor.
// There is a difference on the resource name form between uncompressed data and compressed data.
// For uncompressed data, it is in the following form:
//
// `{instance_name}/uploads/{uuid}/blobs/{hash}/{size}[/{optionalmetadata}]`
//
// For compressed data, it is in the following form:
//
// `{instance_name}/uploads/{uuid}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}[/{optionalmetadata}]`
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
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name, must follow format {instance_name}/uploads/{uuid}/blobs/{hash}/{size}[/{optionalmetadata}] or {instance_name}/uploads/{uuid}/compressed-blobs/{compressor}/{hash}/{size}[/{optionalmetadata}]: %s", name)
	}
	u, err := uuid.Parse(fields[1])
	if err != nil {
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name, second component is not a UUID: %s", fields[1])
	}

	var hash string
	var sizeField string
	switch fields[2] {
	case "blobs":
		fields = fields[3:]
		if len(fields) < 2 {
			return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name, must match format {instance_name}/uploads/{uuid}/blobs/{hash}/{size}[/{optionalmetadata}]: %s", name)
		}
		c = repb.Compressor_IDENTITY
		hash = fields[0]
		sizeField = fields[1]
	case "compressed-blobs":
		fields = fields[3:]
		if len(fields) < 3 {
			return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name, must match format {instance_name}/uploads/{uuid}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}[/{optionalmetadata}]: %s", name)
		}
		if fields[0] != "zstd" {
			return d, u, c, status.Errorf(codes.InvalidArgument, "invalid compressor type, only \"zstd\" is supported: %q", fields[0])
		}
		c = repb.Compressor_ZSTD
		hash = fields[1]
		sizeField = fields[2]
	default:
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name, must follow format {instance_name}/uploads/{uuid}/blobs/{hash}/{size}[/{optionalmetadata}] or {instance_name}/uploads/{uuid}/compressed-blobs/{compressor}/{hash}/{size}[/{optionalmetadata}]: %s", name)
	}

	size, err := strconv.ParseInt(sizeField, 10, 64)
	if err != nil {
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name, size must be an integer: %s", sizeField)
	}
	if size < 0 {
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name, size must be non-negative: %d", size)
	}
	d, err = digest.New(hash, size)
	if err != nil {
		return d, u, c, status.Errorf(codes.InvalidArgument, "invalid resource name, hash is not a valid digest: %s => %s", hash, err)
	}

	return d, u, c, nil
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

	// Acquire (or create) the partial entry and an UploadWriter pointing at
	// the staging file. acquirePartial enforces single-writer semantics:
	// only one stream may hold a partial at a time.
	partial, uw, err := s.acquirePartial(req.expectedDigest, req.uploadID, req.compressor, startOffset)
	if err != nil {
		// ErrBlobExists is signalled via a normal WriteResponse, not an error.
		if errors.Is(err, ErrBlobExists) {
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

	return server.SendAndClose(&bspb.WriteResponse{
		CommittedSize: req.expectedDigest.Size,
	})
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

	// Filter the list in place so that only the missing blobs remain.
	n := 0
	for _, d := range request.BlobDigests {
		dg, err := digest.NewFromProto(d)
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "invalid digest: %v", err)
		}
		if !s.cas.Has(dg) {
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

		if _, putErr := s.cas.Put(data); putErr != nil {
			r.Status = status.New(codes.Internal, fmt.Sprintf("could not store blob in CAS: %v", putErr)).Proto()
			response.Responses = append(response.Responses, r)
			continue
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
