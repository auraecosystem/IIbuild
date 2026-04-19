// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"bytes"
	"fmt"
	"testing"
	"unsafe"

	"github.com/klauspost/compress/zstd"
)

// TestZstdDecodeAllUsesDstBackingArray verifies the invariant that
// DecodeAll writes into the caller-provided dst slice's backing array
// when cap(dst) is >= decompressed size. The mmap-into-file fast path
// in the download code relies on this to decompress directly into a
// file's mapped pages without any heap allocation for the output.
//
// The klauspost/compress zstd decoder reallocates only when
// cap(dst)-len(dst) < FrameContentSize (decoder.go:376 /
// framedec.go:355). If the encoded frame declares FrameContentSize and
// the caller sizes cap(dst) exactly to that size, no reallocation
// occurs and the returned slice shares storage with dst.
func TestZstdDecodeAllUsesDstBackingArray(t *testing.T) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(0))
	if err != nil {
		t.Fatalf("zstd.NewReader: %v", err)
	}
	defer dec.Close()

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	defer enc.Close()

	sizes := []int{0, 1, 128, 4096, 65536, 1 << 20, 8 << 20}
	for _, sz := range sizes {
		t.Run(fmt.Sprintf("size=%d", sz), func(t *testing.T) {
			src := make([]byte, sz)
			for i := range src {
				src[i] = byte(i * 31)
			}
			compressed := enc.EncodeAll(src, nil)

			dst := make([]byte, 0, sz)
			var dstPtr *byte
			if sz > 0 {
				dstPtr = unsafe.SliceData(dst[:cap(dst)])
			}

			result, err := dec.DecodeAll(compressed, dst)
			if err != nil {
				t.Fatalf("DecodeAll: %v", err)
			}
			if len(result) != sz {
				t.Fatalf("result len=%d want %d", len(result), sz)
			}
			if !bytes.Equal(result, src) {
				t.Fatal("decompressed content mismatch")
			}
			if sz == 0 {
				return
			}
			resPtr := unsafe.SliceData(result)
			if resPtr != dstPtr {
				t.Fatalf("result backing array %p differs from dst %p (DecodeAll reallocated)", resPtr, dstPtr)
			}
			if cap(result) != cap(dst) {
				t.Fatalf("result cap=%d dst cap=%d (DecodeAll reallocated)", cap(result), cap(dst))
			}
		})
	}
}

// TestZstdDecodeAllExactCapNoGrow confirms the exact-capacity path: a
// blob compressed with a known frame content size, decompressed into
// dst sized exactly to SizeBytes, never triggers an allocation in
// runDecoder. If this test fails, the mmap fast path must be revised
// (e.g. allocate cap = SizeBytes + compressedBlockOverAlloc = +16).
func TestZstdDecodeAllExactCapNoGrow(t *testing.T) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(0))
	if err != nil {
		t.Fatalf("zstd.NewReader: %v", err)
	}
	defer dec.Close()

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	defer enc.Close()

	const sz = 64 * 1024
	src := bytes.Repeat([]byte("chrome-object-file-contents-"), sz/28+1)[:sz]
	compressed := enc.EncodeAll(src, nil)

	dst := make([]byte, 0, sz)
	origCap := cap(dst)
	origPtr := unsafe.SliceData(dst[:cap(dst)])

	result, err := dec.DecodeAll(compressed, dst)
	if err != nil {
		t.Fatalf("DecodeAll: %v", err)
	}
	if len(result) != sz {
		t.Fatalf("decompressed len=%d want %d", len(result), sz)
	}
	if cap(result) != origCap {
		t.Fatalf("cap changed: got %d want %d (reallocation happened)", cap(result), origCap)
	}
	if unsafe.SliceData(result) != origPtr {
		t.Fatal("backing array changed (reallocation happened)")
	}
	if !bytes.Equal(result, src) {
		t.Fatal("decompressed content mismatch")
	}
}
