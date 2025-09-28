package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

type DigestedFile struct {
	path   string
	size   int64
	digest string
}

func Digester(ctx context.Context, jobs <-chan string, results chan<- DigestedFile) error {
	// Allocate a buffer for reading files
	buf := make([]byte, 1*1024*1024) // 1 MiB

	for f := range jobs {
		// Open the file and calculate its digest
		fd, err := os.Open(f)
		if err != nil {
			if os.IsNotExist(err) {
				// log.Printf("Warning: file %q vanished or is broken symlink, skipping", f.path)
				continue
			}
			return fmt.Errorf("failed to open file: %w", err)
		}
		hasher := sha256.New()
		size, err := io.CopyBuffer(hasher, fd, buf)
		fd.Close()
		if err != nil {
			// This can happen if the file was a symlink to a directory.
			if errors.Is(err, syscall.EISDIR) {
				continue
			}

			return fmt.Errorf("failed to hash file: %w", err)
		}
		digest := hex.EncodeToString(hasher.Sum(nil))

		// Send the result to the results channel
		select {
		case results <- DigestedFile{path: f, size: size, digest: digest}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return nil
}
