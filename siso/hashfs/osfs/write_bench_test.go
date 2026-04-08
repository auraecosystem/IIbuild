// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package osfs

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/siso/o11y/iometrics"
	"go.chromium.org/build/siso/reapi/digest"
)

// Benchmark write strategies for flushing entry data to disk.
//
// Strategies (matching code paths in flushRegularFile / flushWrite):
//
//   original-empty:  osfs.WriteFile(nil), old dedicated d.SizeBytes==0 path
//   original-buf:    osfs.WriteFile(buf), old dedicated len(buf)>0 path
//   current:         WriteDigestData(byteSource) + tmp + rename, current code
//                    for all in-memory data (buf and empty both go here now)
//   file-source:     WriteDigestData(FileSource) + tmp + rename, baseline
//                    for the slow I/O-bound case that genuinely needs it
//
// The proposed ByteSource fast-path in WriteDigestData would recover
// original-buf / original-empty performance without caller special-casing.

func newTestOSFS() *OSFS {
	return &OSFS{IOMetrics: iometrics.New("bench")}
}

func benchWrite(b *testing.B, size int) {
	data := make([]byte, size)
	if size > 0 {
		if _, err := rand.Read(data); err != nil {
			b.Fatal(err)
		}
	}
	ctx := b.Context()
	ofs := newTestOSFS()
	dir := b.TempDir()
	perm := fs.FileMode(0644)
	timeout := 30 * time.Second

	// Original empty path: osfs.WriteFile(ctx, fname, nil, 0644).
	// The old code had: if d.SizeBytes == 0 { osfs.WriteFile(ctx, fname, nil, 0644) }
	// This only makes sense for the empty case but we run it at all sizes
	// to show the nil-vs-data difference is negligible.
	b.Run("original-empty", func(b *testing.B) {
		fname := filepath.Join(dir, "empty")
		b.ReportAllocs()
		for b.Loop() {
			if err := ofs.WriteFile(ctx, fname, nil, perm); err != nil {
				b.Fatal(err)
			}
		}
	})

	// Original buf path: osfs.WriteFile(ctx, fname, buf, mode).
	// The old code had: if len(buf) > 0 { osfs.WriteFile(ctx, fname, buf, e.mode) }
	b.Run("original-buf", func(b *testing.B) {
		fname := filepath.Join(dir, "buf")
		b.ReportAllocs()
		for b.Loop() {
			if err := ofs.WriteFile(ctx, fname, data, perm); err != nil {
				b.Fatal(err)
			}
		}
	})

	// Current code: all in-memory data goes through WriteDigestData + tmp + rename.
	// byteSource wraps []byte, but still gets the full watchdog + bufio +
	// measuring + tmp + rename treatment.
	b.Run("current", func(b *testing.B) {
		fname := filepath.Join(dir, "current-target")
		tmpname := filepath.Join(dir, ".current-target.tmp")
		src := digest.FromBytes("bench", data)
		b.ReportAllocs()
		for b.Loop() {
			if err := ofs.WriteDigestData(ctx, tmpname, src, perm, timeout); err != nil {
				b.Fatal(err)
			}
			if err := ofs.Rename(ctx, tmpname, fname); err != nil {
				b.Fatal(err)
			}
		}
	})

	// Proposed: WriteDigestData with ByteSource fast-path.
	// Same call as "current" but WriteDigestData now detects in-memory
	// bytes and calls WriteFile directly, no tmp, no rename needed.
	b.Run("proposed", func(b *testing.B) {
		fname := filepath.Join(dir, "proposed")
		// Use digest.Source (interface) type, matching real code where
		// e.src is already stored as an interface on the entry struct.
		var src digest.Source = digest.FromBytes("bench", data)
		b.ReportAllocs()
		for b.Loop() {
			if err := ofs.WriteDigestData(ctx, fname, src, perm, timeout); err != nil {
				b.Fatal(err)
			}
		}
	})

	// FileSource: write from a local file via WriteDigestData + tmp + rename.
	// This is the slow I/O-bound case (non-buf, non-clone) that genuinely
	// needs the watchdog and tmp+rename machinery.
	b.Run("file-source", func(b *testing.B) {
		srcpath := filepath.Join(dir, "srcfile")
		if err := os.WriteFile(srcpath, data, 0644); err != nil {
			b.Fatal(err)
		}
		fname := filepath.Join(dir, "filesrc-target")
		tmpname := filepath.Join(dir, ".filesrc-target.tmp")
		src := ofs.FileSource(srcpath, int64(size))
		b.ReportAllocs()
		for b.Loop() {
			if err := ofs.WriteDigestData(ctx, tmpname, src, perm, timeout); err != nil {
				b.Fatal(err)
			}
			if err := ofs.Rename(ctx, tmpname, fname); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkWrite_0B(b *testing.B)   { benchWrite(b, 0) }
func BenchmarkWrite_64B(b *testing.B)  { benchWrite(b, 64) }
func BenchmarkWrite_4KB(b *testing.B)  { benchWrite(b, 4*1024) }
func BenchmarkWrite_64KB(b *testing.B) { benchWrite(b, 64*1024) }
func BenchmarkWrite_1MB(b *testing.B)  { benchWrite(b, 1024*1024) }

// BenchmarkReadBack measures the read-side cost of going through
// Source.Open vs direct []byte access, relevant for ReadFile.
func BenchmarkReadBack(b *testing.B) {
	for _, size := range []int{64, 4096, 64 * 1024, 1024 * 1024} {
		data := make([]byte, size)
		if _, err := rand.Read(data); err != nil {
			b.Fatal(err)
		}
		ctx := b.Context()

		b.Run(formatSize(size)+"/direct-slice", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = data
			}
		})

		b.Run(formatSize(size)+"/source-open", func(b *testing.B) {
			src := digest.FromBytes("bench", data)
			b.ReportAllocs()
			for b.Loop() {
				r, err := src.Open(ctx)
				if err != nil {
					b.Fatal(err)
				}
				_, err = io.ReadAll(r)
				r.Close()
				if err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(formatSize(size)+"/source-open-into", func(b *testing.B) {
			src := digest.FromBytes("bench", data)
			buf := make([]byte, size)
			b.ReportAllocs()
			for b.Loop() {
				r, err := src.Open(ctx)
				if err != nil {
					b.Fatal(err)
				}
				_, err = io.ReadFull(r, buf)
				r.Close()
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func formatSize(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%dMB", n/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%dKB", n/1024)
	default:
		return fmt.Sprintf("%dB", n)
	}
}

// Ensure byteSource satisfies Source at compile time.
var _ digest.Source = digest.FromBytes("", nil)

// Verify that the bytes round-trip through the source correctly.
func TestByteSourceRoundTrip(t *testing.T) {
	data := []byte("hello world")
	src := digest.FromBytes("test", data)
	r, err := src.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("got %q, want %q", got, data)
	}
}
