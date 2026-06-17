package zstdpool

import (
	"runtime"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// warmPool drives n concurrent encodes that all coexist before any returns, so
// the pool is forced to construct n encoders (each having grown its history on a
// multi-block blob). After it returns, those n encoders sit idle in the pool.
func warmPool(p EncoderPool, n int, blob []byte) {
	ready := make(chan struct{}, n)
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			enc := p.Get()
			_ = enc.EncodeAll(blob, nil) // grow hist toward the window
			ready <- struct{}{}
			<-release // hold so all n are live at once
			p.Put(enc)
		})
	}
	for range n {
		<-ready
	}
	close(release)
	wg.Wait()
}

// retainedAfterIdleGC warms a pool, simulates an idle period with several GCs,
// then reports how much heap the pool still pins (measured as the drop when the
// pool is finally released). A channel-backed Pool keeps its encoders across the
// idle GCs; a sync.Pool-backed ReclaimingPool lets the GC drain them.
func retainedAfterIdleGC(makeWarm func() EncoderPool) uint64 {
	p := makeWarm()

	var held, freed runtime.MemStats
	for range 4 { // an idle stretch: a sync.Pool drains here, a channel does not
		runtime.GC()
	}
	runtime.ReadMemStats(&held)
	runtime.KeepAlive(p)

	p = nil
	for range 4 {
		runtime.GC()
	}
	runtime.ReadMemStats(&freed)

	if held.HeapAlloc < freed.HeapAlloc {
		return 0
	}
	return held.HeapAlloc - freed.HeapAlloc
}

// TestReclaimingReleasesWhileChannelRetains is the head-to-head: both pools warm
// to the same n encoders, but after an idle GC the channel Pool still pins them
// while the ReclaimingPool has handed the memory back.
func TestReclaimingReleasesWhileChannelRetains(t *testing.T) {
	const n = 16
	blob := makeBlob(32 << 20)              // multi-block, grows history
	cfg := Config{Level: zstd.SpeedDefault} // default 8 MiB window => ~17.7 MiB/encoder

	chRetained := retainedAfterIdleGC(func() EncoderPool {
		p := New(n, cfg)
		warmPool(p, n, blob)
		return p
	})
	rcRetained := retainedAfterIdleGC(func() EncoderPool {
		p := NewReclaiming(n, cfg)
		warmPool(p, n, blob)
		return p
	})

	t.Logf("warmed %d encoders (~%.0f MiB worst case), then an idle GC:",
		n, mib(uint64(int64(n)*cfg.PerEncoderBytes())))
	t.Logf("  channel Pool    retains %6.1f MiB (held warm)", mib(chRetained))
	t.Logf("  ReclaimingPool  retains %6.1f MiB (released at GC)", mib(rcRetained))

	if chRetained < rcRetained {
		t.Errorf("expected channel pool to retain more; channel=%.1f rc=%.1f MiB",
			mib(chRetained), mib(rcRetained))
	}
	// The reclaiming pool should give back most of it: retain well under half of
	// what the channel pool still holds.
	if rcRetained*2 > chRetained {
		t.Errorf("reclaiming pool did not release: rc=%.1f MiB vs channel=%.1f MiB",
			mib(rcRetained), mib(chRetained))
	}
}

// BenchmarkPoolVariants shows the two pools are equivalent on the hot path: while
// warm, both amortise construction and history away to near-zero per-op alloc.
// The difference between them is idle-time retention (the test above), not steady
// throughput.
func BenchmarkPoolVariants(b *testing.B) {
	blob := makeBlob(1 << 20)
	cfg := Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}
	variants := []struct {
		name string
		p    EncoderPool
	}{
		{"channel", New(runtime.GOMAXPROCS(0), cfg)},
		{"reclaiming", NewReclaiming(runtime.GOMAXPROCS(0), cfg)},
	}
	for _, v := range variants {
		b.Run(v.name, func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					_ = v.p.EncodeAll(blob, nil)
				}
			})
		})
	}
}
