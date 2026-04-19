// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package bytestreamio

import (
	"bytes"
	"testing"

	pb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/protobuf/proto"
)

// TestUnmarshalReadResponseAlias verifies the wire walker matches
// proto.Unmarshal byte-for-byte and that Data aliases the wire buf.
func TestUnmarshalReadResponseAlias(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"empty-bytes", []byte{}},
		{"one-byte", []byte{0x42}},
		{"small", []byte("hello world")},
		{"binary", append(append([]byte{0x00, 0xFF}, bytes.Repeat([]byte{0xAA, 0xBB}, 100)...), 0x55)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := proto.Marshal(&pb.ReadResponse{Data: tc.data})
			if err != nil {
				t.Fatal(err)
			}
			var got pb.ReadResponse
			if err := unmarshalReadResponseAlias(wire, &got); err != nil {
				t.Fatalf("unmarshalReadResponseAlias: %v", err)
			}
			if !bytes.Equal(got.Data, tc.data) {
				t.Errorf("Data: got %x, want %x", got.Data, tc.data)
			}
			// Verify aliasing: Data must point inside wire (when non-empty).
			if len(tc.data) > 0 {
				wireStart := uintptr(0)
				if len(wire) > 0 {
					wireStart = uintptr(0) // placeholder for clarity
					_ = wireStart
				}
				// Mutating wire should mutate Data, because Data aliases wire.
				wireDataIdx := bytes.Index(wire, tc.data)
				if wireDataIdx < 0 {
					t.Fatalf("could not locate Data in wire (regression in test setup)")
				}
				wire[wireDataIdx] ^= 0xFF
				if got.Data[0] != tc.data[0]^0xFF {
					t.Errorf("Data does not alias wire: got Data[0]=%x, want %x",
						got.Data[0], tc.data[0]^0xFF)
				}
			}
		})
	}
}

// TestUnmarshalReadResponseAlias_UnknownField confirms unknown fields
// are skipped without error (proto3 forward-compat).
func TestUnmarshalReadResponseAlias_UnknownField(t *testing.T) {
	// Field 1 (varint), unknown to ReadResponse, then field 10 (data).
	src := &pb.ReadResponse{Data: []byte("payload")}
	wire, err := proto.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	// Prepend an unknown varint field tag (field 1, type 0) + value 0x07.
	// Wire encoding: tag = (1<<3) | 0 = 0x08, value = 0x07.
	mixed := append([]byte{0x08, 0x07}, wire...)
	var got pb.ReadResponse
	if err := unmarshalReadResponseAlias(mixed, &got); err != nil {
		t.Fatalf("unmarshalReadResponseAlias with unknown field: %v", err)
	}
	if !bytes.Equal(got.Data, src.Data) {
		t.Errorf("Data: got %q, want %q", got.Data, src.Data)
	}
}
