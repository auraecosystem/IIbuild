package zstdpool

import "math/rand"

// makeBlob returns a deterministic, semi-compressible blob of n bytes. Most
// bytes are a repeating stamp (compressible); roughly 1 in 17 is pseudo-random
// noise, so the blob neither compresses to nothing nor stays incompressible,
// and any blob over 128 KiB spans multiple zstd blocks and so exercises the
// history window (the EncodeNoHist single-block fast path is only for <=128 KiB
// input). Content is seeded from n, so a given size is reproducible across runs.
func makeBlob(n int) []byte {
	b := make([]byte, n)
	r := rand.New(rand.NewSource(int64(n)*2654435761 + 1))
	const stamp = "zstd-encoder-pool-benchmark-stamp-0123456789abcdef-"
	for i := range b {
		if i%17 == 0 {
			b[i] = byte(r.Intn(256))
		} else {
			b[i] = stamp[i%len(stamp)]
		}
	}
	return b
}

func mib(b uint64) float64 { return float64(b) / (1 << 20) }
