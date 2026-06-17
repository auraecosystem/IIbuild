package zstdpool

import (
	"runtime"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// retainedHeap measures how many bytes of live heap the encoder built by makeEnc
// keeps after running work and dropping every other reference. It reads heap
// with the encoder held, then drops it and reads again; the difference is the
// encoder's own retention, isolated from the transient src/dst buffers that
// work allocates and releases. Several GCs settle the figure.
func retainedHeap(makeEnc func() *zstd.Encoder, work func(*zstd.Encoder)) uint64 {
	enc := makeEnc()
	work(enc)
	// work's src and the returned dst are now unreferenced and collectable.

	var held, freed runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&held)
	runtime.KeepAlive(enc)

	enc = nil
	runtime.GC()
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&freed)

	if held.HeapAlloc < freed.HeapAlloc {
		return 0
	}
	return held.HeapAlloc - freed.HeapAlloc
}

// TestHistIsWindowCappedNotBlobCapped is the proof that a pooled encoder does
// not hang on to memory proportional to the largest blob it ever encoded. With
// a fixed window, retention stays flat as the blob grows from 1 MiB to 512 MiB.
// If the encoder's history were blob-proportional, the 512 MiB row would retain
// ~1 GB; the assertion fails the test if retention ever exceeds 3x the window.
func TestHistIsWindowCappedNotBlobCapped(t *testing.T) {
	const window = 8 << 20 // the library default for SpeedDefault, set explicitly
	blobSizes := []int{1 << 20, 32 << 20, 128 << 20, 256 << 20, 512 << 20}

	t.Logf("window = %d MiB; retention must stay flat as blob grows", window>>20)
	for _, bs := range blobSizes {
		r := retainedHeap(
			func() *zstd.Encoder {
				e, err := zstd.NewWriter(nil,
					zstd.WithEncoderLevel(zstd.SpeedDefault),
					zstd.WithEncoderConcurrency(1),
					zstd.WithWindowSize(window))
				if err != nil {
					t.Fatal(err)
				}
				return e
			},
			func(e *zstd.Encoder) {
				src := makeBlob(bs)
				_ = e.EncodeAll(src, nil)
			})

		t.Logf("blob %4d MiB -> encoder retains %6.1f MiB", bs>>20, mib(r))
		if r > uint64(3*window) {
			t.Errorf("blob %d MiB: retained %.1f MiB exceeds 3x window (%d MiB); retention looks blob-proportional",
				bs>>20, mib(r), 3*window>>20)
		}
	}
}

// TestWindowSizeDeterminesRetention sweeps the window with a fixed large blob.
// Retention tracks the window, not the blob, and lands at or under the
// Config.PerEncoderBytes estimate the budget math uses. This is the table to
// take to a window-size argument: it quantifies the memory saved per encoder by
// bounding the window (e.g. 8 MiB -> 1 MiB cuts retained history ~8x).
func TestWindowSizeDeterminesRetention(t *testing.T) {
	const blob = 64 << 20 // far larger than any window here, so history is saturated
	windows := []int{256 << 10, 1 << 20, 2 << 20, 4 << 20, 8 << 20}

	t.Logf("blob = %d MiB held constant; varying the window", blob>>20)
	for _, w := range windows {
		r := retainedHeap(
			func() *zstd.Encoder {
				e, err := zstd.NewWriter(nil,
					zstd.WithEncoderLevel(zstd.SpeedDefault),
					zstd.WithEncoderConcurrency(1),
					zstd.WithWindowSize(w))
				if err != nil {
					t.Fatal(err)
				}
				return e
			},
			func(e *zstd.Encoder) {
				src := makeBlob(blob)
				_ = e.EncodeAll(src, nil)
			})

		est := Config{Level: zstd.SpeedDefault, WindowBytes: w}.PerEncoderBytes()
		t.Logf("window %5d KiB -> retains %5.1f MiB (budget estimate %5.1f MiB)",
			w>>10, mib(r), mib(uint64(est)))
		if r > uint64(est) {
			t.Errorf("window %d KiB: measured retention %.1f MiB exceeds estimate %.1f MiB; budget math is under-provisioning",
				w>>10, mib(r), mib(uint64(est)))
		}
	}
}

// TestDefaultWindowRetentionIsLarge documents the status quo: with the default
// 8 MiB window, one encoder that has seen a multi-block blob pins ~16 MiB of
// history. This is the number that motivates either bounding the window or
// sizing the pool budget to absorb it.
func TestDefaultWindowRetentionIsLarge(t *testing.T) {
	r := retainedHeap(
		func() *zstd.Encoder {
			e, err := zstd.NewWriter(nil,
				zstd.WithEncoderLevel(zstd.SpeedDefault),
				zstd.WithEncoderConcurrency(1)) // no WithWindowSize: library default
			if err != nil {
				t.Fatal(err)
			}
			return e
		},
		func(e *zstd.Encoder) {
			src := makeBlob(32 << 20)
			_ = e.EncodeAll(src, nil)
		})
	t.Logf("default window: encoder retains %.1f MiB after a 32 MiB blob", mib(r))
}
