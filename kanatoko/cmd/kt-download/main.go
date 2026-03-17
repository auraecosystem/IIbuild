// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// The kt-download binary downloads blobs from an REAPI backend via the ByteStream service.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	charmlog "github.com/charmbracelet/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"go.chromium.org/build/kanatoko/bytesize"
	"go.chromium.org/build/kanatoko/cas"
	"go.chromium.org/build/kanatoko/slogutil"
)

var (
	serverAddr   = flag.String("server", "localhost:50051", "The address of the REAPI server")
	outputDir    = flag.String("output_dir", "", "The directory to write downloaded files to")
	downloadJobs = flag.Int("download_jobs", runtime.GOMAXPROCS(0), "The number of concurrent download jobs to run")
)

// parseBlobRef parses a "hash/size" string into a DigestedFile with Path set
// under the given output directory.
func parseBlobRef(ref string, outDir string) (cas.DigestedFile, error) {
	parts := strings.SplitN(ref, "/", 2)
	if len(parts) != 2 {
		return cas.DigestedFile{}, fmt.Errorf("invalid blob reference %q: expected hash/size", ref)
	}

	hash := parts[0]
	if len(hash) != 64 {
		return cas.DigestedFile{}, fmt.Errorf("invalid blob reference %q: hash must be 64 hex characters", ref)
	}

	size, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return cas.DigestedFile{}, fmt.Errorf("invalid blob reference %q: %w", ref, err)
	}

	return cas.DigestedFile{
		Path:   filepath.Join(outDir, hash),
		Size:   size,
		Digest: hash,
	}, nil
}

func drainResults(results <-chan cas.Result) (count int64, totalSize int64, elapsed time.Duration) {
	start := time.Now()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case r, ok := <-results:
			if !ok {
				elapsed = time.Since(start)
				return
			}
			count++
			totalSize += r.Size
		case <-ticker.C:
			elapsed := time.Since(start)
			size := bytesize.ByteSize(totalSize)
			slog.Info("download in progress", "size", size, "files", count, "elapsed", elapsed, "speed", bytesize.Throughput{Size: size, Duration: elapsed})
		}
	}
}

func main() {
	slog.SetDefault(slog.New(slogutil.NewRoundingHandler(charmlog.Default())))

	flag.Parse()

	if *serverAddr == "" {
		slog.Error("server address must be specified with -server")
		os.Exit(1)
	}

	if *outputDir == "" {
		slog.Error("output directory must be specified with -output_dir")
		os.Exit(1)
	}

	refs := flag.Args()
	if len(refs) == 0 {
		slog.Error("at least one blob reference (hash/size) must be provided as an argument")
		os.Exit(1)
	}

	// Parse all blob references upfront.
	files := make([]cas.DigestedFile, 0, len(refs))
	for _, ref := range refs {
		f, err := parseBlobRef(ref, *outputDir)
		if err != nil {
			slog.Error("failed to parse blob reference", "ref", ref, "error", err)
			os.Exit(1)
		}
		files = append(files, f)
	}

	ctx := context.Background()
	client, err := cas.NewClient(ctx, *serverAddr, cas.ClientOptions{
		DownloadWorkers: *downloadJobs,
	}, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		slog.Error("failed to connect to server", "error", err)
		os.Exit(1)
	}

	slog.Info("starting download", "blobs", len(files))
	results, errc := client.Download(ctx, files)
	count, totalSize, elapsed := drainResults(results)

	if err := <-errc; err != nil {
		slog.Error("download failed", "error", err)
		_ = client.Close()
		os.Exit(1)
	}

	if err := client.Close(); err != nil {
		slog.Error("failed to close client", "error", err)
		os.Exit(1)
	}

	size := bytesize.ByteSize(totalSize)
	slog.Info("download finished", "size", size, "files", count, "elapsed", elapsed, "speed", bytesize.Throughput{Size: size, Duration: elapsed})
}
