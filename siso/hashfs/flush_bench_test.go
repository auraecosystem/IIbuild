// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/siso/hashfs/osfs"
	"go.chromium.org/build/siso/o11y/iometrics"
	"go.chromium.org/build/siso/reapi/digest"
)

// Benchmark flushRegularFile with different data sources and sizes.
// Tests the real flush code path end-to-end, including Lstat,
// MkdirAll, write, and Chtimes.
//
// Each iteration removes the target file first to force the full
// write path (not the matchesFileInfo early return).

func benchFlush(b *testing.B, size int) {
	data := make([]byte, size)
	if size > 0 {
		if _, err := rand.Read(data); err != nil {
			b.Fatal(err)
		}
	}
	ctx := b.Context()
	ofs := &osfs.OSFS{IOMetrics: iometrics.New("bench")}
	dir := b.TempDir()
	timeout := 30 * time.Second
	mtime := time.Now().Truncate(time.Second)
	src := digest.FromBytes("bench", data)

	// Simulate the entry that HashFS.WriteFile creates:
	// src is a digest.Data wrapping byteSource, d is the digest.
	b.Run("flush-bytesource", func(b *testing.B) {
		fname := filepath.Join(dir, "bytesource")
		lready := make(chan bool, 1)
		lready <- true
		e := &entry{
			lready: lready,
			size:   int64(size),
			mtime:  mtime,
			mode:   0644,
			src:    src,
			d:      src.Digest(),
		}
		b.ReportAllocs()
		for b.Loop() {
			os.Remove(fname)
			if err := e.flushRegularFile(ctx, fname, ofs, timeout); err != nil {
				b.Fatal(err)
			}
		}
	})

	// Simulate a file-backed source (e.g. from init or Copy).
	// Uses raw FileSource, matching entries initialized from disk
	// where e.src = osfs.FileSource(fname, fi.Size()).
	b.Run("flush-filesource", func(b *testing.B) {
		srcpath := filepath.Join(dir, "srcfile")
		if err := ofs.WriteFile(ctx, srcpath, data, 0644); err != nil {
			b.Fatal(err)
		}
		fname := filepath.Join(dir, "filesource")
		lready := make(chan bool, 1)
		lready <- true
		fsrc := ofs.FileSource(srcpath, int64(size))
		e := &entry{
			lready: lready,
			size:   int64(size),
			mtime:  mtime,
			mode:   0644,
			src:    fsrc,
			d:      src.Digest(),
		}
		b.ReportAllocs()
		for b.Loop() {
			os.Remove(fname)
			if err := e.flushRegularFile(ctx, fname, ofs, timeout); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkFlush_0B(b *testing.B)   { benchFlush(b, 0) }
func BenchmarkFlush_64B(b *testing.B)  { benchFlush(b, 64) }
func BenchmarkFlush_4KB(b *testing.B)  { benchFlush(b, 4*1024) }
func BenchmarkFlush_64KB(b *testing.B) { benchFlush(b, 64*1024) }
func BenchmarkFlush_1MB(b *testing.B)  { benchFlush(b, 1024*1024) }
