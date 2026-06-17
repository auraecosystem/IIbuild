package zstdpool

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// testBlob returns a deterministic, semi-compressible blob of n bytes. Blobs over
// 128 KiB span multiple zstd blocks and so exercise the encoder's history window.
func testBlob(n int) []byte {
	b := make([]byte, n)
	const pattern = "zstdpool test blob 0123456789abcdef "
	for i := range b {
		b[i] = pattern[i%len(pattern)]
	}
	return b
}

func bothPools(maxConcurrent int, cfg Config) map[string]EncoderPool {
	return map[string]EncoderPool{
		"Pool":           New(maxConcurrent, cfg),
		"ReclaimingPool": NewReclaiming(maxConcurrent, cfg),
	}
}

// TestRoundTrip checks that data compressed through each pool decompresses back to
// the original, for a single-block and a multi-block blob.
func TestRoundTrip(t *testing.T) {
	cfg := Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()

	for name, p := range bothPools(4, cfg) {
		for _, size := range []int{1 << 10, 512 << 10} { // single-block, multi-block
			src := testBlob(size)
			got, err := dec.DecodeAll(p.EncodeAll(src, nil), nil)
			if err != nil {
				t.Fatalf("%s size=%d: decode: %v", name, size, err)
			}
			if !bytes.Equal(got, src) {
				t.Errorf("%s size=%d: round-trip mismatch", name, size)
			}
		}
	}
}

// TestStreamingRoundTrip exercises the streaming path (Get, Reset, Write, Close,
// Put) the production handler uses.
func TestStreamingRoundTrip(t *testing.T) {
	cfg := Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()

	for name, p := range bothPools(4, cfg) {
		src := testBlob(256 << 10)
		var buf bytes.Buffer

		enc := p.Get()
		enc.Reset(&buf)
		if _, err := enc.Write(src); err != nil {
			t.Fatalf("%s: write: %v", name, err)
		}
		if err := enc.Close(); err != nil {
			t.Fatalf("%s: close: %v", name, err)
		}
		p.Put(enc)

		got, err := dec.DecodeAll(buf.Bytes(), nil)
		if err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		if !bytes.Equal(got, src) {
			t.Errorf("%s: streaming round-trip mismatch", name)
		}
	}
}

// TestConcurrencyBound checks that a burst of many goroutines never makes the pool
// construct more encoders than its cap.
func TestConcurrencyBound(t *testing.T) {
	const (
		poolCap = 8
		G       = 256
	)
	p := New(poolCap, Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20})
	src := testBlob(64 << 10)

	var wg sync.WaitGroup
	for range G {
		wg.Go(func() {
			for range 4 {
				_ = p.EncodeAll(src, nil)
			}
		})
	}
	wg.Wait()

	if got := p.Created(); got > poolCap {
		t.Errorf("created %d encoders under G=%d, want <= cap=%d", got, G, poolCap)
	}
}

// TestGetContextSheds checks that when every encoder is busy, GetContext returns
// the context error instead of blocking, and succeeds once a slot frees.
func TestGetContextSheds(t *testing.T) {
	for name, p := range bothPools(1, Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}) {
		busy := p.Get() // hold the only slot

		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := p.GetContext(cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: GetContext on a full pool = %v, want context.Canceled", name, err)
		}

		p.Put(busy) // free the slot

		enc, err := p.GetContext(context.Background())
		if err != nil {
			t.Errorf("%s: GetContext with a free slot: %v", name, err)
		} else {
			p.Put(enc)
		}
	}
}

// TestReclaimingDrainsOnGC contrasts the two variants' idle behaviour without
// measuring heap: after a GC the channel Pool still holds its encoder (a Get
// reuses it), while the ReclaimingPool's sync.Pool has been drained (a Get must
// build a fresh one).
func TestReclaimingDrainsOnGC(t *testing.T) {
	cfg := Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}

	t.Run("channel retains", func(t *testing.T) {
		p := New(1, cfg)
		p.Put(p.Get()) // build one encoder, park it idle
		before := p.Created()
		drainGC()
		p.Put(p.Get()) // should reuse the parked encoder
		if p.Created() != before {
			t.Errorf("channel Pool built a new encoder after GC: %d -> %d", before, p.Created())
		}
	})

	t.Run("reclaiming drains", func(t *testing.T) {
		p := NewReclaiming(1, cfg)
		p.Put(p.Get())
		before := p.Created()
		drainGC()
		p.Put(p.Get()) // the parked encoder was dropped, so this builds a new one
		if p.Created() <= before {
			t.Errorf("ReclaimingPool did not drain on GC: created stayed %d", p.Created())
		}
	})
}

// drainGC forces enough GC cycles to clear a sync.Pool: an item parked in a
// sync.Pool survives into the victim cache on the next GC and is only dropped on
// the one after, so draining takes more than one cycle.
func drainGC() {
	for range 3 {
		runtime.GC()
	}
}

// TestBudgetSizing checks the budget math: a tighter window fits more encoders in
// the same budget, and the cap never drops below 1.
func TestBudgetSizing(t *testing.T) {
	const budget = 1 << 30                                                                   // 1 GiB
	_, wide := NewBudgeted(budget, Config{Level: zstd.SpeedDefault})                         // 8 MiB window
	_, narrow := NewBudgeted(budget, Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}) // 1 MiB window

	if narrow <= wide {
		t.Errorf("expected a smaller window to fit more encoders: 8MiB->%d, 1MiB->%d", wide, narrow)
	}
	if _, n := NewBudgeted(1, Config{Level: zstd.SpeedDefault}); n < 1 {
		t.Errorf("cap floored below 1: got %d", n)
	}
}
