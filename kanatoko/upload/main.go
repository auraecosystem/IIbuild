// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can
// be found in the LICENSE file.

// The kt-upload binary uploads files to an REAPI backend via the ContentAddressableStorage and
// ByteStream services.
package main

import (
	"context"
	"flag"
	"log"
	"runtime"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"go.chromium.org/build/kanatoko/flags"
	"go.chromium.org/build/kanatoko/upload/worker"
)

var (
	serverAddr      = flag.String("server", "localhost:50051", "The address of the REAPI server")
	hashChunkSize   = flags.ByteSize(1 * 1024 * 1024) // 128 MiB
	hashJobs        = flag.Int("hash_jobs", runtime.NumCPU(), "The number of concurrent hashing jobs to run")
	uploadChunkSize = flags.ByteSize(1 * 1024 * 1024) // 1 MiB
	uploadJobs      = flag.Int("upload_jobs", runtime.NumCPU(), "The number of concurrent upload jobs to run")
)

func collectFiles(ctx context.Context, paths []string) chan worker.DigestedFile {
	foundFiles := make(chan string)
	hashedFiles := make(chan worker.DigestedFile)

	// Start directory scanning goroutines.
	scanGroup, scanCtx := errgroup.WithContext(ctx)
	for _, path := range paths {
		scanGroup.Go(func() error {
			return worker.DirScanner(scanCtx, scanGroup, path, foundFiles)
		})
	}

	// Start digester goroutines.
	hashGroup, hashCtx := errgroup.WithContext(ctx)
	for range *hashJobs {
		hashGroup.Go(func() error {
			return worker.Digester(hashCtx, foundFiles, hashedFiles)
		})
	}

	go func() {
		// Close the foundFiles channel once all scanning is done.
		if err := scanGroup.Wait(); err != nil {
			log.Fatalf("Error during directory scanning: %v", err)
		}
		log.Printf("Closing foundFiles channel")
		close(foundFiles)
	}()

	go func() {
		// Close the hashedFiles channel once all digesting is done.
		if err := hashGroup.Wait(); err != nil {
			log.Fatalf("Error during file digesting: %v", err)
		}
		log.Printf("Closing hashedFiles channel")
		close(hashedFiles)
	}()

	return hashedFiles
}

func main() {
	flag.Var(&hashChunkSize, "hash_chunk_size", "The size of the buffer to use for hashing files in bytes (e.g., 4k, 1M)")
	flag.Var(&uploadChunkSize, "upload_chunk_size", "The size of the chunks to use for uploading files in bytes (e.g., 4k, 1M)")
	flag.Parse()

	if *serverAddr == "" {
		log.Fatalf("Server address must be specified with -server")
	}

	paths := flag.Args()
	if len(paths) == 0 {
		log.Fatalf("At least one file or directory path must be provided as an argument")
	}

	// Establish gRPC connection
	conn, err := grpc.NewClient(*serverAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatalf("Failed to connect to server: %v", err)
	}
	defer conn.Close()
	client := bytestream.NewByteStreamClient(conn)

	// Collect all files to upload
	ctx := context.Background()
	filesToUpload := collectFiles(ctx, paths)

	// Start upload workers
	log.Print("Starting upload...")
	count := atomic.Int64{}
	totalSize := atomic.Int64{}
	uploadGroup, uploadCtx := errgroup.WithContext(ctx)
	for range *uploadJobs {
		uploadGroup.Go(func() error {
			return worker.Uploader(uploadCtx, client, filesToUpload, &count, &totalSize)
		})
	}

	// Print statistics during the upload
	now := time.Now()
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				elapsed := time.Since(now)
				totalSizeMB := float64(totalSize.Load()) / (1024 * 1024)
				log.Printf("Uploaded %.2f MB over %d files in %v (%.2f MB/s)\n", totalSizeMB, count.Load(), elapsed, totalSizeMB/elapsed.Seconds())
			case <-uploadCtx.Done():
				return
			}
		}
	}()

	// Wait for all uploads to finish
	log.Print("Waiting for uploads to finish...")
	if err := uploadGroup.Wait(); err != nil {
		log.Fatalf("Error during upload: %v", err)
	}
	log.Print("All uploads finished.")

	// Print final statistics
	elapsed := time.Since(now)
	totalSizeMB := float64(totalSize.Load()) / (1024 * 1024)
	log.Printf("Uploaded %.2f MB over %d files in %v (%.2f MB/s)\n", totalSizeMB, count.Load(), elapsed, totalSizeMB/elapsed.Seconds())

	// Run GC to free up memory before exiting
	runtime.GC()
}
