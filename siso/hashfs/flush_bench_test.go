// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/path"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// delayedBatchFetcher wraps a batch fetcher and adds configurable per-call
// latency to simulate network round-trip time.
type delayedBatchFetcher struct {
	blobs   map[digest.Digest][]byte
	delay   time.Duration
	calls   atomic.Int64
	digests atomic.Int64
}

func newDelayedBatchFetcher(delay time.Duration) *delayedBatchFetcher {
	return &delayedBatchFetcher{
		blobs: make(map[digest.Digest][]byte),
		delay: delay,
	}
}

func (f *delayedBatchFetcher) put(content []byte) digest.Digest {
	d := digest.FromBytes("bench", content)
	f.blobs[d.Digest()] = content
	return d.Digest()
}

func (f *delayedBatchFetcher) GetMulti(ctx context.Context, digests []digest.Digest) (map[digest.Digest][]byte, func(), error) {
	f.calls.Add(1)
	f.digests.Add(int64(len(digests)))
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	result := make(map[digest.Digest][]byte, len(digests))
	for _, d := range digests {
		if data, ok := f.blobs[d]; ok {
			// Copy to simulate real RPC: protobuf deserialization
			// allocates a fresh []byte per blob.
			cp := make([]byte, len(data))
			copy(cp, data)
			result[d] = cp
		}
	}
	return result, func() {}, nil
}

func (f *delayedBatchFetcher) reset() {
	f.calls.Store(0)
	f.digests.Store(0)
}

// setupFlushHelper creates a HashFS with n entries of the given size,
// ready for flushing.
func setupFlushHelper(tb testing.TB, fetcher *delayedBatchFetcher, sequential bool, n int, fileSize int) (*hashfs.HashFS, string, []path.Path) {
	tb.Helper()
	ctx := context.Background()
	dir := tb.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	_ = os.MkdirAll(filepath.Join(dir, "gen"), 0755)
	hfs, err := hashfs.New(ctx, hashfs.Option{
		BatchFetcher:    fetcher,
		SequentialFlush: sequential,
	})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { hfs.Close(ctx) })

	now := time.Now()
	names := make([]path.Path, n)
	for i := range n {
		name := path.Path(fmt.Sprintf("gen/file_%05d.h", i))
		content := make([]byte, fileSize)
		// Make unique content per file by writing i as the first 8 bytes.
		// The rest is zero-filled but the unique prefix guarantees unique digests.
		for k := 0; k < 8; k++ {
			content[k] = byte(i >> (k * 8))
		}
		d := fetcher.put(content)
		err := hfs.Update(ctx, dir, []hashfs.UpdateEntry{{
			Name:        name,
			Entry:       &merkletree.Entry{Name: name, Data: digest.NewData(nil, d)},
			Mode:        0644,
			ModTime:     now,
			CmdHash:     []byte("bench-cmd"),
			UpdatedTime: now,
			IsChanged:   true,
		}})
		if err != nil {
			tb.Fatalf("Update(%s): %v", name, err)
		}
		names[i] = name
	}
	return hfs, dir, names
}

// resetFlushEntries re-registers entries so they need flushing again.
func resetFlushEntries(tb testing.TB, hfs *hashfs.HashFS, dir string, fetcher *delayedBatchFetcher, n int, fileSize int) []path.Path {
	tb.Helper()
	ctx := context.Background()
	now := time.Now()
	names := make([]path.Path, n)
	for i := range n {
		name := path.Path(fmt.Sprintf("gen/file_%05d.h", i))
		content := make([]byte, fileSize)
		// Make unique content per file by writing i as the first 8 bytes.
		// The rest is zero-filled but the unique prefix guarantees unique digests.
		for k := 0; k < 8; k++ {
			content[k] = byte(i >> (k * 8))
		}
		d := fetcher.put(content)
		err := hfs.Update(ctx, dir, []hashfs.UpdateEntry{{
			Name:        name,
			Entry:       &merkletree.Entry{Name: name, Data: digest.NewData(nil, d)},
			Mode:        0644,
			ModTime:     now,
			CmdHash:     []byte("bench-cmd"),
			UpdatedTime: now,
			IsChanged:   true,
		}})
		if err != nil {
			tb.Fatalf("Update(%s): %v", name, err)
		}
		names[i] = name
	}
	return names
}

// TestFlushPeakMemory measures peak HeapInuse DURING Flush via a poller
// goroutine. This captures actual live memory at any point, not just
// post-Flush residuals.
func TestFlushPeakMemory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		files    int
		fileSize int
	}{
		{"2500x4KB", 2500, 4 * 1024},
		{"2500x64KB", 2500, 64 * 1024},
		{"1000x256KB", 1000, 256 * 1024},
		{"500x1MB", 500, 1024 * 1024},
		// Link-step scale: many small .o files
		{"8000x256KB", 8000, 256 * 1024},  // ~2GB total
	} {
		for _, strategy := range []struct {
			name       string
			sequential bool
		}{
			{"pipelined", false},
			{"sequential", true},
		} {
			t.Run(tc.name+"/"+strategy.name, func(t *testing.T) {
				ctx := t.Context()
				fetcher := newDelayedBatchFetcher(0)
				hfs, dir, _ := setupFlushHelper(t, fetcher, strategy.sequential, tc.files, tc.fileSize)
				names := resetFlushEntries(t, hfs, dir, fetcher, tc.files, tc.fileSize)
				fetcher.reset()

				runtime.GC()
				runtime.GC()
				var before runtime.MemStats
				runtime.ReadMemStats(&before)

				// Peak HeapInuse poller: reads MemStats at ~1ms cadence.
				var peakHeap uint64
				var peakSamples int64
				done := make(chan struct{})
				go func() {
					var m runtime.MemStats
					for {
						select {
						case <-done:
							return
						default:
						}
						runtime.ReadMemStats(&m)
						if m.HeapInuse > peakHeap {
							peakHeap = m.HeapInuse
						}
						peakSamples++
						time.Sleep(100 * time.Microsecond)
					}
				}()

				err := hfs.Flush(ctx, dir, names)
				close(done)
				if err != nil {
					t.Fatalf("Flush: %v", err)
				}

				var after runtime.MemStats
				runtime.ReadMemStats(&after)

				peakGrowth := int64(peakHeap) - int64(before.HeapInuse)
				afterGrowth := int64(after.HeapInuse) - int64(before.HeapInuse)
				totalAlloc := after.TotalAlloc - before.TotalAlloc
				expectedData := int64(tc.files) * int64(tc.fileSize)

				t.Logf("data=%dMB peak_heap_growth=%dMB after_heap_growth=%dMB total_alloc=%dMB samples=%d getmulti_calls=%d",
					expectedData>>20, peakGrowth>>20, afterGrowth>>20, totalAlloc>>20, peakSamples, fetcher.calls.Load())
			})
		}
	}
}

func BenchmarkFlush(b *testing.B) {
	for _, bc := range []struct {
		name     string
		files    int
		fileSize int
		delay    time.Duration
	}{
		{"100files/4KB", 100, 4 * 1024, 0},
		{"1000files/4KB", 1000, 4 * 1024, 0},
		{"2500files/4KB", 2500, 4 * 1024, 0},
		{"2500files/64KB", 2500, 64 * 1024, 0},
		{"1000files/256KB", 1000, 256 * 1024, 0},
		{"500files/1MB", 500, 1024 * 1024, 0},
	} {
		for _, strategy := range []struct {
			name       string
			sequential bool
		}{
			{"pipelined", false},
			{"sequential", true},
		} {
			name := bc.name + "/" + strategy.name
			b.Run(name, func(b *testing.B) {
				fetcher := newDelayedBatchFetcher(bc.delay)
				hfs, dir, _ := setupFlushHelper(b, fetcher, strategy.sequential, bc.files, bc.fileSize)
				ctx := b.Context()
				b.ResetTimer()
				for range b.N {
					b.StopTimer()
					names := resetFlushEntries(b, hfs, dir, fetcher, bc.files, bc.fileSize)
					fetcher.reset()
					b.StartTimer()
					if err := hfs.Flush(ctx, dir, names); err != nil {
						b.Fatalf("Flush: %v", err)
					}
				}
			})
		}
	}
}
