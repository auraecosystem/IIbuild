package zstdpool

import (
	"bytes"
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

func testConfig() Config {
	return Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}
}

// TestRoundTrip checks that data compressed through the pool decompresses back to
// the original, for a single-block and a multi-block blob.
func TestRoundTrip(t *testing.T) {
	p := New(4, testConfig())
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()

	for _, size := range []int{1 << 10, 512 << 10} { // single-block, multi-block
		src := testBlob(size)
		got, err := dec.DecodeAll(p.EncodeAll(src, nil), nil)
		if err != nil {
			t.Fatalf("size=%d: decode: %v", size, err)
		}
		if !bytes.Equal(got, src) {
			t.Errorf("size=%d: round-trip mismatch", size)
		}
	}
}

// TestStreamingRoundTrip exercises the streaming path (Get, Reset, Write, Close,
// Put) the production handler uses.
func TestStreamingRoundTrip(t *testing.T) {
	p := New(4, testConfig())
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()

	src := testBlob(256 << 10)
	var buf bytes.Buffer

	enc, pooled := p.Get()
	enc.Reset(&buf)
	if _, err := enc.Write(src); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := enc.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	p.Put(enc, pooled)

	got, err := dec.DecodeAll(buf.Bytes(), nil)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(got, src) {
		t.Error("streaming round-trip mismatch")
	}
}

// TestReuse checks that the pool reuses encoders. sync.Pool gives best-effort
// reuse, not a guarantee (the runtime may reclaim idle encoders at any GC), so
// the test asserts that under steady sequential use reuse dominates construction.
func TestReuse(t *testing.T) {
	p := New(4, testConfig())
	src := testBlob(64 << 10)
	for range 1000 {
		_ = p.EncodeAll(src, nil)
	}
	if p.Reused() <= p.Created() {
		t.Errorf("reuse did not dominate: built=%d reused=%d", p.Created(), p.Reused())
	}
	if p.AdHoc() != 0 {
		t.Errorf("sequential use should never go ad-hoc, got AdHoc=%d", p.AdHoc())
	}
}

// TestAdHocFallback checks that when all tokens are in use Get does not block but
// returns a transient ad-hoc encoder, and that the token frees up again on Put.
func TestAdHocFallback(t *testing.T) {
	p := New(1, testConfig()) // a single token makes contention deterministic

	e1, pooled1 := p.Get() // holds the only token
	if !pooled1 {
		t.Fatal("first Get should hold a token (pooled=true)")
	}

	e2, pooled2 := p.Get() // token exhausted -> ad-hoc
	if pooled2 {
		t.Error("second Get should be ad-hoc (pooled=false) while the token is held")
	}
	if p.AdHoc() != 1 {
		t.Errorf("AdHoc=%d, want 1", p.AdHoc())
	}
	p.Put(e2, pooled2) // dropping the ad-hoc one does not free a token

	p.Put(e1, pooled1) // releases the token

	e3, pooled3 := p.Get() // token free again -> pooled
	if !pooled3 {
		t.Error("after releasing the token, Get should be pooled again")
	}
	p.Put(e3, pooled3)
}

// TestReleasesIdleEncodersOnGC is the property a bursty-with-valleys workload
// needs: idle encoders are not pinned forever. After a quiet stretch (GC) the
// pooled encoder has been reclaimed, so the next Get rebuilds it. The check uses
// the Created counter, no heap measurement.
func TestReleasesIdleEncodersOnGC(t *testing.T) {
	p := New(2, testConfig())
	enc, pooled := p.Get() // build one encoder...
	p.Put(enc, pooled)     // ...and return it to the warm set
	before := p.Created()

	// A sync.Pool item survives into the victim cache on the next GC and is
	// dropped on the one after, so draining takes more than one cycle.
	for range 3 {
		runtime.GC()
	}

	enc, pooled = p.Get() // the idle encoder was released, so this builds a fresh one
	p.Put(enc, pooled)
	if p.Created() <= before {
		t.Errorf("pool did not release its idle encoder on GC: created stayed %d", p.Created())
	}
}

// TestConcurrentEncode is a race-detector smoke test for concurrent Get/Put.
func TestConcurrentEncode(t *testing.T) {
	p := New(8, testConfig())
	src := testBlob(64 << 10)

	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			for range 8 {
				if out := p.EncodeAll(src, nil); len(out) == 0 {
					t.Error("empty compressed output")
				}
			}
		})
	}
	wg.Wait()
}

// TestBudgetSizing checks the budget math: a tighter window fits more encoders in
// the same warm-set budget, and the size never drops below 1.
func TestBudgetSizing(t *testing.T) {
	const budget = 1 << 30                                                                   // 1 GiB
	_, wide := NewBudgeted(budget, Config{Level: zstd.SpeedDefault})                         // 8 MiB window
	_, narrow := NewBudgeted(budget, Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}) // 1 MiB window

	if narrow <= wide {
		t.Errorf("expected a smaller window to fit more encoders: 8MiB->%d, 1MiB->%d", wide, narrow)
	}
	if _, n := NewBudgeted(1, Config{Level: zstd.SpeedDefault}); n < 1 {
		t.Errorf("warm-set size floored below 1: got %d", n)
	}
}

// TestEstimatedEncoderBytesByLevel checks the estimate tracks the level's table
// footprint, so NewBudgeted does not over-provision the high-compression levels:
// at the same window, Best (~51 MiB tables) must estimate far more than Default
// (~1.25 MiB), and so buy proportionally fewer warm encoders for a fixed budget.
func TestEstimatedEncoderBytesByLevel(t *testing.T) {
	const window = 1 << 20
	def := Config{Level: zstd.SpeedDefault, WindowBytes: window}.EstimatedEncoderBytes()
	best := Config{Level: zstd.SpeedBestCompression, WindowBytes: window}.EstimatedEncoderBytes()
	if best < 5*def {
		t.Errorf("Best estimate %d not much larger than Default %d; budget would over-provision Best", best, def)
	}

	const budget = 1 << 30
	_, defN := NewBudgeted(budget, Config{Level: zstd.SpeedDefault, WindowBytes: window})
	_, bestN := NewBudgeted(budget, Config{Level: zstd.SpeedBestCompression, WindowBytes: window})
	if bestN >= defN {
		t.Errorf("expected Best to buy fewer warm encoders than Default: best=%d def=%d", bestN, defN)
	}
}
