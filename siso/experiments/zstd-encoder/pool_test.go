package zstdpool

import (
	"bytes"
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

	enc := p.Get()
	enc.Reset(&buf)
	if _, err := enc.Write(src); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := enc.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	p.Put(enc)

	got, err := dec.DecodeAll(buf.Bytes(), nil)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(got, src) {
		t.Error("streaming round-trip mismatch")
	}
}

// TestReuse checks that a returned encoder is reused rather than rebuilt.
func TestReuse(t *testing.T) {
	p := New(2, testConfig())

	p.Put(p.Get()) // miss: builds one, then caches it
	if p.Created() != 1 || p.Reused() != 0 {
		t.Fatalf("after first Get: built=%d reused=%d, want 1/0", p.Created(), p.Reused())
	}

	p.Put(p.Get()) // hit: reuses the cached one
	if p.Created() != 1 || p.Reused() != 1 {
		t.Errorf("after reuse: built=%d reused=%d, want 1/1", p.Created(), p.Reused())
	}
}

// TestRetainedBoundedByCacheSize checks that returning more encoders than the
// cache holds keeps only cacheSize warm and drops the rest.
func TestRetainedBoundedByCacheSize(t *testing.T) {
	const cacheSize = 4
	p := New(cacheSize, testConfig())

	// Build more encoders than the cache can hold (each Get misses, since nothing
	// is returned yet), then return them all. Only cacheSize are kept.
	held := make([]*zstd.Encoder, 0, cacheSize+3)
	for range cacheSize + 3 {
		held = append(held, p.Get())
	}
	for _, e := range held {
		p.Put(e)
	}
	if got := p.Created(); got != cacheSize+3 {
		t.Fatalf("built %d encoders, want %d", got, cacheSize+3)
	}

	// Draining the cache yields exactly cacheSize reuses; the next Get must miss.
	reusedBefore, createdBefore := p.Reused(), p.Created()
	for range cacheSize {
		_ = p.Get() // hold them, do not return, so the cache empties
	}
	if got := p.Reused() - reusedBefore; got != cacheSize {
		t.Errorf("drained %d reuses, want cacheSize=%d", got, cacheSize)
	}
	_ = p.Get() // cache empty now: a miss
	if got := p.Created() - createdBefore; got != 1 {
		t.Errorf("after draining the cache, next Get built %d, want 1", got)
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
// the same budget, and the cache size never drops below 1.
func TestBudgetSizing(t *testing.T) {
	const budget = 1 << 30                                                                   // 1 GiB
	_, wide := NewBudgeted(budget, Config{Level: zstd.SpeedDefault})                         // 8 MiB window
	_, narrow := NewBudgeted(budget, Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}) // 1 MiB window

	if narrow <= wide {
		t.Errorf("expected a smaller window to fit more encoders: 8MiB->%d, 1MiB->%d", wide, narrow)
	}
	if _, n := NewBudgeted(1, Config{Level: zstd.SpeedDefault}); n < 1 {
		t.Errorf("cache size floored below 1: got %d", n)
	}
}
