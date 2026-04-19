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

// readResponseCodec is a per-stream CodecV2 that aliases ReadResponse.Data
// into the gRPC receive buffer instead of allocating a fresh slice per chunk.
// Other message types use the standard proto codec. The Reader claims the
// buffer via take() and Frees it before the next Recv or on Close.
type readResponseCodec struct {
	std encoding.CodecV2
	buf mem.Buffer
}

func newReadResponseCodec() *readResponseCodec {
	return &readResponseCodec{std: encoding.GetCodecV2(encproto.Name)}
}

// Name returns "" so gRPC keeps the wire content-type "application/grpc";
// RBE 404s the "application/grpc+proto" that a "proto" name would derive.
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

// take transfers the last Unmarshal's buffer to the caller, which must Free it.
func (c *readResponseCodec) take() mem.Buffer {
	b := c.buf
	c.buf = nil
	return b
}

// unmarshalReadResponseAlias parses ReadResponse with out.Data aliased into
// wire, which must stay alive while out.Data is read.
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
