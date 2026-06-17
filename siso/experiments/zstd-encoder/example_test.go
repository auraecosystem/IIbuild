package zstdpool_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
	zstdpool "go.chromium.org/build/siso/experiments/zstd-encoder"
)

// Compressor is the production shape: one instance owned by the process,
// constructed at startup from a memory budget, exposing a context-aware
// streaming API and a few metrics. In siso this would be built once and its
// Compress called from the CAS-read / client-send handler. The atomic counters
// stand in for whatever metrics system the service uses (expvar, prometheus, …).
type Compressor struct {
	pool zstdpool.EncoderPool

	inFlight  atomic.Int64
	waitNanos atomic.Int64
	rejected  atomic.Int64
}

// NewCompressor sizes the pool to a memory budget. This traffic is bursty with
// idle valleys, so it uses the reclaiming pool (memory returns to the GC when
// quiet); a steady service would use zstdpool.NewBudgeted instead. The cap the
// budget bought is logged so capacity is observable at startup.
func NewCompressor(budgetBytes int64) *Compressor {
	cfg := zstdpool.Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}
	pool, n := zstdpool.NewReclaimingBudgeted(budgetBytes, cfg)
	log.Printf("zstd encoder pool: %d concurrent for a %d MiB budget", n, budgetBytes>>20)
	return &Compressor{pool: pool}
}

// Compress streams src -> zstd -> dst, bounded by the pool's admission cap. It
// blocks (cancellably) until an encoder is free; if ctx is cancelled or its
// deadline passes while waiting, it returns that error so the caller sheds the
// request instead of the pool growing without bound.
func (c *Compressor) Compress(ctx context.Context, dst io.Writer, src io.Reader) error {
	start := time.Now()
	enc, err := c.pool.GetContext(ctx)
	if err != nil {
		c.rejected.Add(1)
		return fmt.Errorf("acquire encoder: %w", err)
	}
	c.waitNanos.Add(int64(time.Since(start)))
	c.inFlight.Add(1)
	defer func() {
		c.inFlight.Add(-1)
		enc.Reset(nil)  // drop the reference to dst so a pooled-idle encoder pins no connection
		c.pool.Put(enc) // always return the encoder, on success or error
	}()

	enc.Reset(dst)
	if _, err := io.Copy(enc, src); err != nil {
		_ = enc.Close() // flush/cleanup encoder state before it goes back to the pool
		return fmt.Errorf("compress: %w", err)
	}
	return enc.Close()
}

// LogStats reports the metrics a real service would export.
func (c *Compressor) LogStats() {
	log.Printf("zstd pool: in-flight=%d encoders-built=%d rejected=%d",
		c.inFlight.Load(), c.pool.Created(), c.rejected.Load())
}

// Example shows the normal path: construct once at startup, then compress a blob
// per request (here, reading from a buffer and writing to another, standing in
// for reading from CAS and writing to a client).
func Example() {
	c := NewCompressor(64 << 20) // 64 MiB budget, sized once at startup

	blob := bytes.Repeat([]byte("siso compiled object blob; "), 8192)
	var compressed bytes.Buffer
	if err := c.Compress(context.Background(), &compressed, bytes.NewReader(blob)); err != nil {
		fmt.Println("compress error:", err)
		return
	}

	dec, _ := zstd.NewReader(nil)
	defer dec.Close()
	got, _ := dec.DecodeAll(compressed.Bytes(), nil)

	fmt.Printf("round-trip=%v compressed-smaller=%v\n",
		bytes.Equal(got, blob), compressed.Len() < len(blob))
	// Output: round-trip=true compressed-smaller=true
}

// ExampleCompressor_loadShedding shows the production payoff of GetContext: when
// every encoder is busy, a request with a deadline sheds load instead of hanging
// or growing memory.
func ExampleCompressor_loadShedding() {
	pool := zstdpool.New(1, zstdpool.Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20})
	c := &Compressor{pool: pool}

	busy := pool.Get() // hold the only encoder
	defer pool.Put(busy)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := c.Compress(ctx, io.Discard, bytes.NewReader([]byte("data")))

	fmt.Println("shed on deadline:", errors.Is(err, context.DeadlineExceeded))
	// Output: shed on deadline: true
}
