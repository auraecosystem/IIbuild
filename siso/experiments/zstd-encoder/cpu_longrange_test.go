package zstdpool

import (
	"math/rand"
	"os"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// makeLongRangeBlob tiles one random period-sized chunk to fill total bytes. The
// chunk is incompressible (random), so the only redundancy is the exact repeat
// at every multiple of period. A window smaller than period cannot reach the
// previous copy (so the data looks incompressible and there are no distant match
// candidates); a window >= period finds the repeat (high ratio, and many distant
// candidates for the search-based levels to evaluate). This is the data shape
// that makes window size matter, the opposite of the short-range synthetic blob.
func makeLongRangeBlob(total, period int) []byte {
	r := rand.New(rand.NewSource(99))
	chunk := make([]byte, period)
	r.Read(chunk)
	b := make([]byte, 0, total)
	for len(b) < total {
		b = append(b, chunk...)
	}
	return b[:total]
}

// TestWindowCPUAndRatioLongRange reports throughput and ratio for each
// (level, window) on data whose redundancy lives at 1 MiB range. It is the
// honest version of the window-CPU question: on data that uses the window,
// what does a larger window cost in CPU, and what does it buy in ratio.
func TestWindowCPUAndRatioLongRange(t *testing.T) {
	const total = 16 << 20
	const period = 1 << 20
	blob := makeLongRangeBlob(total, period)

	levels := []struct {
		name  string
		level zstd.EncoderLevel
	}{
		{"Default", zstd.SpeedDefault},
		{"Better", zstd.SpeedBetterCompression},
		{"Best", zstd.SpeedBestCompression},
	}
	windows := []int{512 << 10, 1 << 20, 8 << 20}

	t.Logf("blob %d MiB, redundancy at %d MiB range", total>>20, period>>20)
	t.Logf("%-9s %-10s %-10s %s", "level", "window", "MB/s", "ratio")
	for _, lv := range levels {
		for _, w := range windows {
			enc, err := zstd.NewWriter(nil,
				zstd.WithEncoderLevel(lv.level),
				zstd.WithEncoderConcurrency(1),
				zstd.WithWindowSize(w))
			if err != nil {
				t.Fatal(err)
			}
			var dst []byte
			res := testing.Benchmark(func(b *testing.B) {
				b.SetBytes(int64(len(blob)))
				for b.Loop() {
					dst = enc.EncodeAll(blob, dst[:0])
				}
			})
			out := len(enc.EncodeAll(blob, nil))
			enc.Close()

			mbps := float64(res.Bytes) * float64(res.N) / res.T.Seconds() / 1e6
			ratio := float64(total) / float64(out)
			t.Logf("%-9s %-7d KiB %-10.1f %.2fx", lv.name, w>>10, mbps, ratio)
		}
	}
}

// TestWindowCPUAndRatioCorpus runs the same throughput-and-ratio sweep over a
// real corpus (set ZPOOL_BLOB_DIR), encoding each blob independently the way the
// service does. This is the honest confirmation that window CPU impact on real
// build outputs matches the synthetic finding.
func TestWindowCPUAndRatioCorpus(t *testing.T) {
	if os.Getenv("ZPOOL_BLOB_DIR") == "" {
		t.Skip("set ZPOOL_BLOB_DIR to a real corpus (e.g. sampled out/Default/obj/*.o)")
	}
	blobs := loadBlobs(t)
	var total int64
	for _, b := range blobs {
		total += int64(len(b))
	}

	levels := []struct {
		name  string
		level zstd.EncoderLevel
	}{
		{"Default", zstd.SpeedDefault},
		{"Better", zstd.SpeedBetterCompression},
		{"Best", zstd.SpeedBestCompression},
	}
	windows := []int{1 << 20, 8 << 20}

	t.Logf("corpus: %d blobs, %.1f MiB total, encoded one-by-one", len(blobs), mib(uint64(total)))
	t.Logf("%-9s %-10s %-10s %s", "level", "window", "MB/s", "ratio")
	for _, lv := range levels {
		for _, w := range windows {
			enc, err := zstd.NewWriter(nil,
				zstd.WithEncoderLevel(lv.level),
				zstd.WithEncoderConcurrency(1),
				zstd.WithWindowSize(w))
			if err != nil {
				t.Fatal(err)
			}
			var dst []byte
			res := testing.Benchmark(func(b *testing.B) {
				b.SetBytes(total)
				for b.Loop() {
					for _, blob := range blobs {
						dst = enc.EncodeAll(blob, dst[:0])
					}
				}
			})
			var out int64
			for _, blob := range blobs {
				out += int64(len(enc.EncodeAll(blob, nil)))
			}
			enc.Close()

			mbps := float64(res.Bytes) * float64(res.N) / res.T.Seconds() / 1e6
			ratio := float64(total) / float64(out)
			t.Logf("%-9s %-7d KiB %-10.1f %.2fx", lv.name, w>>10, mbps, ratio)
		}
	}
}
