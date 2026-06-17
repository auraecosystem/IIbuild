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

// NewCompressor sizes the warm cache to the expected typical concurrency. Spikes
// above it are served by ad-hoc encoders that are dropped after use, so this need
// not cover the peak; watch pool.Created vs pool.Reused and grow it if the miss
// rate is high.
func NewCompressor(typicalConcurrency int) *Compressor {
	cfg := zstdpool.Config{Level: zstd.SpeedDefault, WindowBytes: 1 << 20}
	return &Compressor{pool: zstdpool.New(typicalConcurrency, cfg)}
}

// Compress streams src -> zstd -> dst. Get never blocks, so a request is never
// queued behind the pool; under a spike it builds a transient encoder instead.
func (c *Compressor) Compress(dst io.Writer, src io.Reader) error {
	enc := c.pool.Get()
	defer func() {
		enc.Reset(nil)  // drop the dst reference so a cached encoder pins no connection
		c.pool.Put(enc) // cache for reuse, or drop if the cache is full
	}()

	enc.Reset(dst)
	if _, err := io.Copy(enc, src); err != nil {
		_ = enc.Close() // flush/cleanup encoder state before it goes back to the pool
		return fmt.Errorf("compress: %w", err)
	}
	return enc.Close()
}

// LogStats reports the churn metric a real service would export: the share of
// requests that reused a warm encoder instead of building one.
func (c *Compressor) LogStats() {
	built, reused := c.pool.Created(), c.pool.Reused()
	log.Printf("zstd pool: built=%d reused=%d (%.1f%% reuse)",
		built, reused, 100*float64(reused)/float64(built+reused))
}

// Example shows the normal path: construct once at startup, then compress a blob
// per request (here, reading from a buffer and writing to another, standing in
// for reading from CAS and writing to a client).
func Example() {
	c := NewCompressor(16)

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

// ExampleCompressor_reuse shows the churn win: a warm cache serves a stream of
// requests by reusing a single encoder, so almost nothing is constructed.
func ExampleCompressor_reuse() {
	c := NewCompressor(16)

	blob := bytes.Repeat([]byte("blob "), 4096)
	for range 100 {
		var buf bytes.Buffer
		if err := c.Compress(&buf, bytes.NewReader(blob)); err != nil {
			fmt.Println("compress error:", err)
			return
		}
	}

	fmt.Printf("100 sequential requests built %d encoder(s)\n", c.pool.Created())
	// Output: 100 sequential requests built 1 encoder(s)
}
