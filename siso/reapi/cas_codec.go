// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"fmt"
	"sync"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/encoding"
	encproto "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// batchReadBlobsCodec is a CodecV2 that fast-paths
// BatchReadBlobsResponse by aliasing each Response.Data into the
// receive buffer instead of letting proto.Unmarshal allocate a fresh
// byte slice per blob. On a chrome cache-warm build that copy was
// the single largest allocator (~28 GB / 17% of total alloc_space).
//
// All other message types fall back to the standard proto codec.
//
// Lifetime: callers MUST keep the underlying wire buffer alive while
// reading aliased fields. Use the codec via NewBatchReadBlobsCodec and
// the per-call ReleaseResponse helper paired with grpc.ForceCodecV2.
type batchReadBlobsCodec struct {
	std encoding.CodecV2
}

// newBatchReadBlobsCodec returns the zero-copy codec wrapping the
// standard proto codec. Marshal and the unmarshal of any non
// BatchReadBlobsResponse value pass through unchanged.
func newBatchReadBlobsCodec() *batchReadBlobsCodec {
	return &batchReadBlobsCodec{std: encoding.GetCodecV2(encproto.Name)}
}

// Name returns "" so that gRPC's setCallInfoCodec leaves
// callInfo.contentSubtype empty and the outgoing content-type stays
// "application/grpc" (matching the default codec). RBE's frontend
// rejects "application/grpc+proto" with HTTP 404 for BatchReadBlobs
// as well as for ByteStream, so we cannot let ForceCodecV2 derive
// the subtype from "proto".
func (c *batchReadBlobsCodec) Name() string { return "" }

func (c *batchReadBlobsCodec) Marshal(v any) (mem.BufferSlice, error) {
	return c.std.Marshal(v)
}

func (c *batchReadBlobsCodec) Unmarshal(data mem.BufferSlice, v any) error {
	resp, ok := v.(*rpb.BatchReadBlobsResponse)
	if !ok {
		return c.std.Unmarshal(data, v)
	}
	// MaterializeToBuffer is zero-copy when data is already a single
	// buffer (the common case for sub-10 MB BatchReadBlobs replies);
	// otherwise it concatenates into one pool buffer.
	buf := data.MaterializeToBuffer(mem.DefaultBufferPool())
	if err := unmarshalBatchReadBlobsResponseAlias(buf.ReadOnlyData(), resp); err != nil {
		buf.Free()
		return err
	}
	wireBufs.Store(resp, buf)
	return nil
}

// wireBufs holds the wire buffer alive for each *BatchReadBlobsResponse
// returned by the zero-copy codec until the caller invokes
// releaseBatchReadBlobsResponse.
var wireBufs sync.Map // *rpb.BatchReadBlobsResponse -> mem.Buffer

// releaseBatchReadBlobsResponse drops the wire buffer reference held
// for resp by the zero-copy codec. After this call any byte slices
// inside resp (notably r.Data) are no longer safe to read: the
// underlying buffer is returned to gRPC's pool and may be overwritten.
func releaseBatchReadBlobsResponse(resp *rpb.BatchReadBlobsResponse) {
	if resp == nil {
		return
	}
	if v, ok := wireBufs.LoadAndDelete(resp); ok {
		v.(mem.Buffer).Free()
	}
}

// unmarshalBatchReadBlobsResponseAlias parses BatchReadBlobsResponse
// wire bytes into out. Each Response.Data slice points into wire; the
// hash strings inside Response.Digest are copied (small) so the
// returned digests can be used as map keys past wire's lifetime.
//
// Status.details, when present, is parsed via proto.Unmarshal because
// it is a repeated google.protobuf.Any with non-trivial structure;
// errors from CAS are rare so this slow path is acceptable.
func unmarshalBatchReadBlobsResponseAlias(wire []byte, out *rpb.BatchReadBlobsResponse) error {
	out.Reset()
	for len(wire) > 0 {
		num, typ, n := protowire.ConsumeTag(wire)
		if n < 0 {
			return protowire.ParseError(n)
		}
		wire = wire[n:]
		if num == 1 { // repeated Response responses = 1
			if typ != protowire.BytesType {
				return fmt.Errorf("BatchReadBlobsResponse.responses: wire type %d", typ)
			}
			body, m := protowire.ConsumeBytes(wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r := &rpb.BatchReadBlobsResponse_Response{}
			if err := unmarshalBatchReadBlobsResponseEntryAlias(body, r); err != nil {
				return err
			}
			out.Responses = append(out.Responses, r)
			wire = wire[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, wire)
		if m < 0 {
			return protowire.ParseError(m)
		}
		wire = wire[m:]
	}
	return nil
}

func unmarshalBatchReadBlobsResponseEntryAlias(wire []byte, r *rpb.BatchReadBlobsResponse_Response) error {
	for len(wire) > 0 {
		num, typ, n := protowire.ConsumeTag(wire)
		if n < 0 {
			return protowire.ParseError(n)
		}
		wire = wire[n:]
		switch num {
		case 1: // Digest digest = 1
			if typ != protowire.BytesType {
				return fmt.Errorf("Response.digest: wire type %d", typ)
			}
			body, m := protowire.ConsumeBytes(wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			d := &rpb.Digest{}
			if err := unmarshalDigestCopyHash(body, d); err != nil {
				return err
			}
			r.Digest = d
			wire = wire[m:]
		case 2: // bytes data = 2
			if typ != protowire.BytesType {
				return fmt.Errorf("Response.data: wire type %d", typ)
			}
			b, m := protowire.ConsumeBytes(wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Data = b // ALIAS: shares storage with wire buffer.
			wire = wire[m:]
		case 3: // google.rpc.Status status = 3
			if typ != protowire.BytesType {
				return fmt.Errorf("Response.status: wire type %d", typ)
			}
			body, m := protowire.ConsumeBytes(wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			st := &status.Status{}
			if err := proto.Unmarshal(body, st); err != nil {
				return err
			}
			r.Status = st
			wire = wire[m:]
		case 4: // Compressor.Value compressor = 4
			if typ != protowire.VarintType {
				return fmt.Errorf("Response.compressor: wire type %d", typ)
			}
			v, m := protowire.ConsumeVarint(wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Compressor = rpb.Compressor_Value(v)
			wire = wire[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			wire = wire[m:]
		}
	}
	return nil
}

// unmarshalDigestCopyHash parses a Digest. Hash is COPIED out of wire
// so the resulting digest.Hash string is safe to use as a map key
// (the wire buffer may be reused after release).
func unmarshalDigestCopyHash(wire []byte, d *rpb.Digest) error {
	for len(wire) > 0 {
		num, typ, n := protowire.ConsumeTag(wire)
		if n < 0 {
			return protowire.ParseError(n)
		}
		wire = wire[n:]
		switch num {
		case 1: // string hash = 1
			if typ != protowire.BytesType {
				return fmt.Errorf("Digest.hash: wire type %d", typ)
			}
			b, m := protowire.ConsumeBytes(wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			d.Hash = string(b) // copy: 64 bytes, used as map key.
			wire = wire[m:]
		case 2: // int64 size_bytes = 2
			if typ != protowire.VarintType {
				return fmt.Errorf("Digest.size_bytes: wire type %d", typ)
			}
			v, m := protowire.ConsumeVarint(wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			d.SizeBytes = int64(v)
			wire = wire[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			wire = wire[m:]
		}
	}
	return nil
}
