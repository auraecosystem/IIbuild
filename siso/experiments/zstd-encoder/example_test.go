package zstdpool_test

import (
	"bytes"
	"fmt"
	"io"
	"log"

	"github.com/klauspost/compress/zstd"
	zstdpool "go.chromium.org/build/siso/experiments/zstd-encoder"
)

// Compressor is the production shape: one instance owned by the process,
// constructed at startup, exposing a streaming Compress. In siso this would be
// built once and its Compress called from the CAS-read / client-send handler.
type Compressor struct {
	pool *zstdpool.Pool
}

// NewCompressor sizes the warm set from a memory budget. The pool reuses encoders
// under load and releases them at GC during idle valleys; spikes past the warm
// set are served by transient ad-hoc encoders rather than blocking. Watch
// Created/Reused/AdHoc and grow the budget if the ad-hoc rate is high.
func NewCompressor(budgetBytes int64) *Compressor {
	cfg := zstdpool.Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}
	pool, n := zstdpool.NewBudgeted(budgetBytes, cfg)
	log.Printf("zstd encoder pool: warm set up to %d encoders for a %d MiB budget", n, budgetBytes>>20)
	return &Compressor{pool: pool}
}

// Compress streams src -> zstd -> dst. Get never blocks: under a spike past the
// warm set it builds a transient encoder instead of queuing the request.
func (c *Compressor) Compress(dst io.Writer, src io.Reader) error {
	enc, pooled := c.pool.Get()
	defer func() {
		enc.Reset(nil)          // drop the dst reference so a pooled encoder pins no connection
		c.pool.Put(enc, pooled) // return to the warm set, or drop the ad-hoc one
	}()

	enc.Reset(dst)
	if _, err := io.Copy(enc, src); err != nil {
		_ = enc.Close() // flush/cleanup encoder state before it goes back to the pool
		return fmt.Errorf("compress: %w", err)
	}
	return enc.Close()
}

// LogStats reports the churn metrics a real service would export.
func (c *Compressor) LogStats() {
	reused, built, adhoc := c.pool.Reused(), c.pool.Created(), c.pool.AdHoc()
	total := reused + built + adhoc
	log.Printf("zstd pool: reused=%d built=%d adhoc=%d (%.1f%% reuse)",
		reused, built, adhoc, 100*float64(reused)/float64(total))
}

// Example shows the normal path: construct once at startup, then compress a blob
// per request (here, reading from a buffer and writing to another, standing in
// for reading from CAS and writing to a client).
func Example() {
	c := NewCompressor(64 << 20)

	blob := bytes.Repeat([]byte("siso compiled object blob; "), 8192)
	var compressed bytes.Buffer
	if err := c.Compress(&compressed, bytes.NewReader(blob)); err != nil {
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

// ExampleCompressor_reuse shows the churn win: the pool serves a stream of
// requests mostly by reusing encoders, so far fewer are constructed than
// requests handled. (sync.Pool reuse is best-effort and it releases idle encoders
// at GC, so it is not a hard guarantee, but reuse dominates in steady use.)
func ExampleCompressor_reuse() {
	c := NewCompressor(64 << 20)

	blob := bytes.Repeat([]byte("blob "), 4096)
	for range 100 {
		var buf bytes.Buffer
		if err := c.Compress(&buf, bytes.NewReader(blob)); err != nil {
			fmt.Println("compress error:", err)
			return
		}
	}

	fmt.Println("reuse dominates construction:", c.pool.Reused() > c.pool.Created())
	// Output: reuse dominates construction: true
}
