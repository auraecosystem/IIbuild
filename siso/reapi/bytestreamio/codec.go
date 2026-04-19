// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package bytestreamio

import (
	"fmt"

	pb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc/encoding"
	encproto "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/encoding/protowire"
)

// readResponseCodec is a per-stream CodecV2 that fast-paths
// ByteStream.Read by aliasing ReadResponse.Data into the receive
// buffer instead of letting proto.Unmarshal allocate a fresh byte
// slice per chunk. On a chrome cache-warm build this allocation was
// the largest remaining gRPC-side allocator (~7.4 GB / 6% of total
// alloc_space), driven by ByteStream downloads of cached outputs.
//
// All other message types (notably the outgoing ReadRequest) fall
// back to the standard proto codec.
//
// Lifetime: each Reader owns one codec instance. After Recv returns
// successfully, the Reader takes ownership of the buffer via take(),
// holds it while bytes from resp.Data remain unread, and Frees it
// before the next Recv (or on Close).
type readResponseCodec struct {
	std encoding.CodecV2
	buf mem.Buffer
}

func newReadResponseCodec() *readResponseCodec {
	return &readResponseCodec{std: encoding.GetCodecV2(encproto.Name)}
}

// Name returns "" so that gRPC's setCallInfoCodec leaves
// callInfo.contentSubtype empty and the outgoing content-type stays
// "application/grpc" (matching the default codec). RBE's bytestream
// frontend rejects "application/grpc+proto" with HTTP 404 even though
// it accepts the same content-type for the CAS service, so we cannot
// let ForceCodecV2 derive the subtype from "proto".
func (c *readResponseCodec) Name() string { return "" }

func (c *readResponseCodec) Marshal(v any) (mem.BufferSlice, error) {
	return c.std.Marshal(v)
}

func (c *readResponseCodec) Unmarshal(data mem.BufferSlice, v any) error {
	resp, ok := v.(*pb.ReadResponse)
	if !ok {
		return c.std.Unmarshal(data, v)
	}
	buf := data.MaterializeToBuffer(mem.DefaultBufferPool())
	if err := unmarshalReadResponseAlias(buf.ReadOnlyData(), resp); err != nil {
		buf.Free()
		return err
	}
	if c.buf != nil {
		c.buf.Free()
	}
	c.buf = buf
	return nil
}

// take returns the buffer captured by the most recent successful
// Unmarshal and clears the codec's reference. Caller takes ownership
// and must Free.
func (c *readResponseCodec) take() mem.Buffer {
	b := c.buf
	c.buf = nil
	return b
}

// unmarshalReadResponseAlias parses ReadResponse wire bytes into out.
// out.Data points into wire; the caller must keep wire alive while
// reading out.Data.
func unmarshalReadResponseAlias(wire []byte, out *pb.ReadResponse) error {
	out.Reset()
	for len(wire) > 0 {
		num, typ, n := protowire.ConsumeTag(wire)
		if n < 0 {
			return protowire.ParseError(n)
		}
		wire = wire[n:]
		if num == 10 { // bytes data = 10
			if typ != protowire.BytesType {
				return fmt.Errorf("ReadResponse.data: wire type %d", typ)
			}
			b, m := protowire.ConsumeBytes(wire)
			if m < 0 {
				return protowire.ParseError(m)
			}
			out.Data = b // ALIAS: shares storage with wire buffer.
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
