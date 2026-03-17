// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// The kt-upload binary uploads files to an REAPI backend via the ContentAddressableStorage and
// ByteStream services.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"runtime"
	"time"

	charmlog "github.com/charmbracelet/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"go.chromium.org/build/kanatoko/bytesize"
	"go.chromium.org/build/kanatoko/cas"
	"go.chromium.org/build/kanatoko/slogutil"
)

var (
	serverAddr      = flag.String("server", "localhost:50051", "The address of the REAPI server")
	hashChunkSize   = 1 * bytesize.MiB
	hashJobs        = flag.Int("hash_jobs", runtime.GOMAXPROCS(0), "The number of concurrent hashing jobs to run")
	uploadChunkSize = 1 * bytesize.MiB
	uploadJobs      = flag.Int("upload_jobs", runtime.GOMAXPROCS(0), "The number of concurrent upload jobs to run")
)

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
			slog.Info("upload in progress", "size", size, "files", count, "elapsed", elapsed, "speed", bytesize.Throughput{Size: size, Duration: elapsed})
		}
	}
}

func main() {
	slog.SetDefault(slog.New(slogutil.NewRoundingHandler(charmlog.Default())))

	flag.Var(&hashChunkSize, "hash_chunk_size", "the size of the buffer to use for hashing files in bytes (e.g., 4k, 1m)")
	flag.Var(&uploadChunkSize, "upload_chunk_size", "the size of the chunks to use for uploading files in bytes (e.g., 4k, 1m)")
	flag.Parse()

	if *serverAddr == "" {
		slog.Error("server address must be specified with -server")
		os.Exit(1)
	}

	paths := flag.Args()
	if len(paths) == 0 {
		slog.Error("at least one file or directory path must be provided as an argument")
		os.Exit(1)
	}

	ctx := context.Background()
	client, err := cas.NewClient(ctx, *serverAddr, cas.ClientOptions{
		HashChunkSize:   int(hashChunkSize),
		HashWorkers:     *hashJobs,
		UploadChunkSize: int(uploadChunkSize),
		UploadWorkers:   *uploadJobs,
	}, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		slog.Error("failed to connect to server", "error", err)
		os.Exit(1)
	}

	slog.Info("starting upload")
	results, errc := client.Upload(ctx, paths)
	count, totalSize, elapsed := drainResults(results)

	if err := <-errc; err != nil {
		slog.Error("upload failed", "error", err)
		_ = client.Close()
		os.Exit(1)
	}

	if err := client.Close(); err != nil {
		slog.Error("failed to close client", "error", err)
		os.Exit(1)
	}

	size := bytesize.ByteSize(totalSize)
	slog.Info("upload finished", "size", size, "files", count, "elapsed", elapsed, "speed", bytesize.Throughput{Size: size, Duration: elapsed})
}
