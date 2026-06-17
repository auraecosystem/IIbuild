package zstdpool

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// TestPoolBoundsEncoderCount proves the admission cap: under a burst of G
// goroutines, the pool never constructs more than maxConcurrent encoders, so
// retained encoder memory is bounded regardless of load. This is the guard the
// unbounded sync.Pool lacks (see TestUnboundedPoolIsNotBounded).
func TestPoolBoundsEncoderCount(t *testing.T) {
	const G = 1024
	cap := runtime.GOMAXPROCS(0)
	p := New(cap, Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20})
	blob := makeBlob(1 << 20)

	var wg sync.WaitGroup
	for range G {
		wg.Go(func() {
			for range 8 {
				_ = p.EncodeAll(blob, nil)
			}
		})
	}
	wg.Wait()

	if got := p.Created(); got > int64(cap) {
		t.Errorf("created %d encoders under G=%d, want <= cap=%d", got, G, cap)
	}
	t.Logf("G=%d goroutines, pool created only %d encoders (cap=%d); worst-case retained ~%.0f MiB",
		G, p.Created(), cap, mib(uint64(int64(cap)*Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}.PerEncoderBytes())))
}

// TestUnboundedPoolIsNotBounded is the cautionary contrast: a plain sync.Pool
// of encoders constructs encoders up to peak concurrency, which under a burst
// is the live-encoder count that drove the ~60 GB heap in the microbench. No
// assertion; it just reports how many encoders a naive pool would create.
func TestUnboundedPoolIsNotBounded(t *testing.T) {
	const G = 1024
	var created atomic.Int64
	pool := sync.Pool{New: func() any {
		created.Add(1)
		e, _ := zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedDefault),
			zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(1<<20))
		return e
	}}
	blob := makeBlob(1 << 20)

	start := make(chan struct{}) // release all goroutines at once to maximise peak concurrency
	var wg sync.WaitGroup
	for range G {
		wg.Go(func() {
			<-start
			enc := pool.Get().(*zstd.Encoder)
			_ = enc.EncodeAll(blob, nil)
			pool.Put(enc)
		})
	}
	close(start)
	wg.Wait()

	t.Logf("unbounded sync.Pool created %d encoders under a G=%d burst (~%.0f MiB worst case at 1 MiB window)",
		created.Load(), G, mib(uint64(created.Load()*Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}.PerEncoderBytes())))
}

// TestBudgetSizing shows NewBudgeted turning a memory budget into a concurrency
// cap, and how bounding the window multiplies the encoders a fixed budget buys.
func TestBudgetSizing(t *testing.T) {
	const budget = 2 << 30 // 2 GiB
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"default-window-8MiB", Config{Level: zstd.SpeedDefault}},
		{"window-1MiB", Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}},
		{"window-256KiB", Config{Level: zstd.SpeedDefault, WindowBytes: 256 << 10}},
		{"fastest-1MiB", Config{Level: zstd.SpeedFastest, WindowBytes: 1 << 20}},
	} {
		_, n := NewBudgeted(budget, tc.cfg)
		t.Logf("%-20s per-encoder ~%5.1f MiB -> %4d encoders fit in %d GiB",
			tc.name, mib(uint64(tc.cfg.PerEncoderBytes())), n, budget>>30)
	}
}

var blobSizes = []struct {
	name string
	size int
}{
	{"1KiB", 1 << 10},
	{"64KiB", 64 << 10},
	{"1MiB", 1 << 20},
	{"32MiB", 32 << 20},
}

// BenchmarkEncode compares the three strategies per blob size under RunParallel:
//
//	fresh_default: zstd.NewWriter per call, library default concurrency. This is
//	               the naive current pattern; EncodeAll then fills a GOMAXPROCS
//	               channel of block encoders, the worst case for allocation.
//	fresh_conc1:   zstd.NewWriter per call, concurrency 1. Isolates the cost of
//	               construction alone (no block fan-out).
//	pooled:        this package. Construction and history are amortised away.
//
// Read B/op and allocs/op: that is the churn the GC mark workers were paying for.
func BenchmarkEncode(b *testing.B) {
	for _, bs := range blobSizes {
		blob := makeBlob(bs.size)

		b.Run(fmt.Sprintf("fresh_default/%s", bs.name), func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					enc, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
					_ = enc.EncodeAll(blob, nil)
					enc.Close()
				}
			})
		})

		b.Run(fmt.Sprintf("fresh_conc1/%s", bs.name), func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					enc, _ := zstd.NewWriter(nil,
						zstd.WithEncoderLevel(zstd.SpeedDefault),
						zstd.WithEncoderConcurrency(1))
					_ = enc.EncodeAll(blob, nil)
					enc.Close()
				}
			})
		})

		b.Run(fmt.Sprintf("pooled/%s", bs.name), func(b *testing.B) {
			p := New(runtime.GOMAXPROCS(0), Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20})
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					_ = p.EncodeAll(blob, nil)
				}
			})
		})
	}
}

// BenchmarkWindowCPUByLevel shows that window CPU impact is level-dependent:
// negligible for the hash-based fast levels (fixed-size tables, window only
// bounds match reach), but real for the search-based Better/Best levels, where
// a larger window means more candidate positions to evaluate per byte.
func BenchmarkWindowCPUByLevel(b *testing.B) {
	blob := makeBlob(8 << 20)
	levels := []struct {
		name  string
		level zstd.EncoderLevel
	}{
		{"Default", zstd.SpeedDefault},
		{"Better", zstd.SpeedBetterCompression},
		{"Best", zstd.SpeedBestCompression},
	}
	windows := []int{256 << 10, 1 << 20, 8 << 20}
	for _, lv := range levels {
		for _, w := range windows {
			b.Run(fmt.Sprintf("%s/win%dKiB", lv.name, w>>10), func(b *testing.B) {
				enc, err := zstd.NewWriter(nil,
					zstd.WithEncoderLevel(lv.level),
					zstd.WithEncoderConcurrency(1),
					zstd.WithWindowSize(w))
				if err != nil {
					b.Fatal(err)
				}
				defer enc.Close()
				dst := make([]byte, 0, len(blob))
				b.SetBytes(int64(len(blob)))
				for b.Loop() {
					dst = enc.EncodeAll(blob, dst[:0])
				}
			})
		}
	}
}

// BenchmarkWindowCPU isolates the CPU cost of the window size at a fixed level,
// single-threaded so per-byte cost is visible without scheduler noise. b.SetBytes
// makes the output read as MB/s. A window >= blob size behaves identically (no
// back-reference can reach past the blob start), so the large-blob rows are the
// informative sweep; the 128 KiB single-block row is the control (window is
// never touched on the EncodeNoHist path, so it should stay flat).
//
// CPU impact is data-dependent (match search cost depends on redundancy and its
// range): re-run with a real corpus before trusting absolute numbers.
func BenchmarkWindowCPU(b *testing.B) {
	windows := []int{256 << 10, 1 << 20, 2 << 20, 4 << 20, 8 << 20}
	sizes := []struct {
		name string
		size int
	}{
		{"128KiB_1block", 128 << 10},
		{"1MiB", 1 << 20},
		{"8MiB", 8 << 20},
		{"32MiB", 32 << 20},
	}
	for _, sz := range sizes {
		blob := makeBlob(sz.size)
		for _, w := range windows {
			b.Run(fmt.Sprintf("%s/win%dKiB", sz.name, w>>10), func(b *testing.B) {
				enc, err := zstd.NewWriter(nil,
					zstd.WithEncoderLevel(zstd.SpeedDefault),
					zstd.WithEncoderConcurrency(1),
					zstd.WithWindowSize(w))
				if err != nil {
					b.Fatal(err)
				}
				defer enc.Close()
				dst := make([]byte, 0, len(blob))
				b.SetBytes(int64(len(blob)))
				b.ReportAllocs()
				for b.Loop() {
					dst = enc.EncodeAll(blob, dst[:0])
				}
			})
		}
	}
}
