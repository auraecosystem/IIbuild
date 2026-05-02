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
	"strconv"
	"strings"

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
)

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

func (s *Service) newWriteRequestReader(ws bspb.ByteStream_WriteServer) (*writeRequestReader, error) {
	req, err := ws.Recv()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to receive initial request from client: %v", err)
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
		return nil, err
	}
	if r.writeOffset < 0 {
		return nil, status.Error(codes.InvalidArgument, "write_offset must be non-negative")
	} else if r.writeOffset > 0 {
		return nil, status.Error(codes.Unimplemented, "initial write_offset > 0 is not supported")
	}
	if r.compressor != repb.Compressor_IDENTITY && r.compressor != repb.Compressor_ZSTD {
		return nil, status.Error(codes.InvalidArgument, "unsupported compression algorithm")
	}

	r.writeOffset += int64(len(req.Data))

	return &r, nil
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
func (s *Service) Write(server bspb.ByteStream_WriteServer) (err error) {
	req, err := s.newWriteRequestReader(server)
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
	if s.vp != nil && s.cas.Has(req.expectedDigest) {
		if err := s.discardUpload(req); err != nil {
			return err
		}
		s.vp.MarkPresent(srvcfg.InvocationID(server.Context()), req.expectedDigest)
		uploadAccepted = true
		return server.SendAndClose(&bspb.WriteResponse{
			CommittedSize: req.expectedDigest.Size,
		})
	}

	// Create an UploadWriter for the blob that will store it in the CAS.
	uw, err := s.cas.NewUploadWriter(req.expectedDigest, req.uploadID)
	if err != nil {
		if errors.Is(err, ErrBlobExists) {
			uploadAccepted = true
			return server.SendAndClose(blobAlreadyExists(req.expectedDigest, req.compressor))
		} else if errors.Is(err, fs.ErrExist) {
			return status.Error(codes.InvalidArgument, "upload with same uuid already in progress")
		}
		return status.Errorf(codes.Internal, "could not create temporary file for upload: %v", err)
	}

	// Read the data through a zstd.Decoder if it's compressed.
	var r io.WriterTo = req
	if req.compressor == repb.Compressor_ZSTD {
		decoder := s.decoderPool.Get().(*zstd.Decoder)
		if err := decoder.Reset(req); err != nil {
			return status.Errorf(codes.Internal, "failed to reset decoder: %v", err)
		}
		defer func() {
			_ = decoder.Reset(nil)
			s.decoderPool.Put(decoder)
		}()
		r = decoder
	}

	// We don't need to check the number of written bytes vs. the expected count,
	// because `uw.Close()` does this during verification of the digest already.
	if _, err = r.WriteTo(uw); err != nil {
		if errors.Is(err, ErrBlobExists) {
			uploadAccepted = true
			return server.SendAndClose(blobAlreadyExists(req.expectedDigest, req.compressor))
		}
		return status.Errorf(codes.Internal, "write during upload failed: %v", err)
	}

	if err := uw.Close(); err != nil {
		var dme *DigestMismatchError
		if errors.As(err, &dme) {
			return status.Error(codes.InvalidArgument, err.Error())
		}
		return status.Errorf(codes.Internal, "upload failed: %v", err)
	}
	uw = nil
	uploadAccepted = true

	if s.vp != nil {
		s.vp.MarkPresent(srvcfg.InvocationID(server.Context()), req.expectedDigest)
	}

	// Send the response to the client.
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
func (s *Service) QueryWriteStatus(ctx context.Context, request *bspb.QueryWriteStatusRequest) (resp *bspb.QueryWriteStatusResponse, err error) {
	defer func() {
		if err != nil {
			slog.Error("QueryWriteStatus", "resource", request.ResourceName, "error", err)
		} else {
			slog.Info("QueryWriteStatus", "resource", request.ResourceName)
		}
	}()

	d, _, _, err := parseWriteResource(request.ResourceName)
	if err != nil {
		return nil, err
	}

	// Check if the file exists in the CAS, if yes, the upload is complete.
	if s.cas.Has(d) {
		return &bspb.QueryWriteStatusResponse{
			CommittedSize: d.Size,
			Complete:      true,
		}, nil
	}

	// We don't support resuming uploads yet, so just always return that we don't have any data.
	return &bspb.QueryWriteStatusResponse{
		CommittedSize: 0,
		Complete:      false,
	}, nil
}
