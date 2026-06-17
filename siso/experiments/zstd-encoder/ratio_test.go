package zstdpool

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// loadBlobs returns the corpus to measure compression ratio against. Point it at
// real data with ZPOOL_BLOB_DIR=/path/to/blobs (every regular file under that
// directory is read as one blob); without it, a synthetic corpus is used so the
// test still runs, but synthetic ratios do not justify a production window
// change. Use real CAS blobs for that decision.
func loadBlobs(t *testing.T) [][]byte {
	dir := os.Getenv("ZPOOL_BLOB_DIR")
	if dir == "" {
		t.Log("ZPOOL_BLOB_DIR unset; using synthetic blobs (set it to real CAS blobs for a meaningful ratio)")
		return [][]byte{
			makeBlob(256 << 10),
			makeBlob(1 << 20),
			makeBlob(4 << 20),
			makeBlob(16 << 20),
		}
	}
	var blobs [][]byte
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(data) > 0 {
			blobs = append(blobs, data)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("reading %s: %v", dir, err)
	}
	if len(blobs) == 0 {
		t.Fatalf("no blobs found under %s", dir)
	}
	t.Logf("loaded %d blobs from %s", len(blobs), dir)
	return blobs
}

// TestCompressionRatioByWindow is the data you take to a window-size argument:
// it reports the compression ratio at each window size over the corpus, so the
// ratio cost of bounding the window is a measured number rather than a guess.
// Run with ZPOOL_BLOB_DIR pointed at real CAS blobs:
//
//	ZPOOL_BLOB_DIR=/path/to/blobs go test -run TestCompressionRatioByWindow -v
func TestCompressionRatioByWindow(t *testing.T) {
	blobs := loadBlobs(t)
	var total int64
	for _, b := range blobs {
		total += int64(len(b))
	}
	windows := []int{256 << 10, 1 << 20, 2 << 20, 4 << 20, 8 << 20}

	// One pass per window: record the compressed size, then report ratio and the
	// size cost relative to the 8 MiB window (the production baseline).
	out := make(map[int]int64, len(windows))
	for _, w := range windows {
		enc, err := zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedDefault),
			zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(w))
		if err != nil {
			t.Fatal(err)
		}
		var sum int64
		for _, b := range blobs {
			sum += int64(len(enc.EncodeAll(b, nil)))
		}
		enc.Close()
		out[w] = sum
	}

	baseline := out[8<<20]
	t.Logf("corpus: %d blobs, %.1f MiB total", len(blobs), mib(uint64(total)))
	t.Logf("%-12s %-8s %-14s %s", "window", "ratio", "compressed", "size vs 8MiB")
	for _, w := range windows {
		ratio := float64(total) / float64(out[w])
		delta := (float64(out[w])/float64(baseline) - 1) * 100
		t.Logf("%-7d KiB  %-8.4f %-14d %+.2f%%", w>>10, ratio, out[w], delta)
	}
}
