package worker

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"golang.org/x/sync/errgroup"
)

func DirScanner(ctx context.Context, g *errgroup.Group, path string, results chan<- string) error {
	dir, err := os.Open(path)
	if err != nil {
		log.Printf("Warning: failed to open %q: %v", path, err)
		return fmt.Errorf("failed to open %q: %w", path, err)
	}

	entries, err := dir.ReadDir(0)
	dir.Close()
	if err != nil {
		log.Printf("Warning: failed to read directory %q: %v", path, err)
		return fmt.Errorf("failed to read directory %q: %w", path, err)
	}

	for _, entry := range entries {
		fullPath := filepath.Join(path, entry.Name())
		if entry.IsDir() {
			// Ignore .git directories.
			if entry.Name() == ".git" {
				continue
			}

			// Recursively scan the directory in a new goroutine.
			g.Go(func() error {
				return DirScanner(ctx, g, fullPath, results)
			})
		} else {
			select {
			case results <- fullPath:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}

	return nil
}
