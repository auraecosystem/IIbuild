// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"context"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
)

const defaultInstance = "default_instance"

// ClientOptions configures the CAS client.
type ClientOptions struct {
	HashWorkers     int // default: runtime.GOMAXPROCS(0)
	HashChunkSize   int // default: 1 MiB
	UploadWorkers   int // default: runtime.GOMAXPROCS(0)
	UploadChunkSize int // default: 1 MiB
	DownloadWorkers int // default: runtime.GOMAXPROCS(0)
}

func (o *ClientOptions) setDefaults() {
	if o.HashWorkers <= 0 {
		o.HashWorkers = runtime.GOMAXPROCS(0)
	}
	if o.HashChunkSize <= 0 {
		o.HashChunkSize = 1 << 20
	}
	if o.UploadWorkers <= 0 {
		o.UploadWorkers = runtime.GOMAXPROCS(0)
	}
	if o.UploadChunkSize <= 0 {
		o.UploadChunkSize = 1 << 20
	}
	if o.DownloadWorkers <= 0 {
		o.DownloadWorkers = runtime.GOMAXPROCS(0)
	}
}

type hashJob struct {
	ctx  context.Context
	path string
	out  chan<- DigestedFile
	errc chan<- error
	wg   *sync.WaitGroup
}

type uploadJob struct {
	ctx  context.Context
	file DigestedFile
	out  chan<- Result
	errc chan<- error
	wg   *sync.WaitGroup
}

type downloadJob struct {
	ctx  context.Context
	file DigestedFile
	out  chan<- Result
	errc chan<- error
	wg   *sync.WaitGroup
}

type cachedBlob struct {
	path  string
	mtime time.Time
}

// Client owns a gRPC connection and manages concurrent CAS operations
// through persistent worker goroutines.
type Client struct {
	conn     *grpc.ClientConn
	bsClient bytestream.ByteStreamClient
	opts     ClientOptions
	ctx      context.Context
	cancel   context.CancelFunc

	// Persistent worker input channels.
	hashCh     chan hashJob
	uploadCh   chan uploadJob
	downloadCh chan downloadJob

	// Upload dedup: singleflight + done-cache.
	ulGroup singleflight.Group
	ulDone  sync.Map // map[digest string]struct{}

	// Download dedup: singleflight + file cache.
	dlGroup singleflight.Group
	dlCache sync.Map // map[digest string]cachedBlob

	wg sync.WaitGroup // tracks persistent worker goroutines
}

// NewClient connects to the REAPI server and starts persistent workers.
func NewClient(ctx context.Context, serverAddr string, opts ClientOptions, dialOpts ...grpc.DialOption) (*Client, error) {
	opts.setDefaults()

	conn, err := grpc.NewClient(serverAddr, dialOpts...)
	if err != nil {
		return nil, err
	}

	cctx, cancel := context.WithCancel(ctx)
	c := &Client{
		conn:       conn,
		bsClient:   bytestream.NewByteStreamClient(conn),
		opts:       opts,
		ctx:        cctx,
		cancel:     cancel,
		hashCh:     make(chan hashJob),
		uploadCh:   make(chan uploadJob),
		downloadCh: make(chan downloadJob),
	}

	for range opts.HashWorkers {
		c.wg.Add(1)
		go hashWorker(c)
	}
	for range opts.UploadWorkers {
		c.wg.Add(1)
		go uploadWorker(c)
	}
	for range opts.DownloadWorkers {
		c.wg.Add(1)
		go downloadWorker(c)
	}

	return c, nil
}

// Upload scans paths, digests files, and uploads them concurrently.
// Returns a results channel and an error channel. The error channel
// receives the first error (or nil) after the results channel closes.
func (c *Client) Upload(ctx context.Context, paths []string) (<-chan Result, <-chan error) {
	results := make(chan Result)
	errc := make(chan error, 1)
	foundFiles := make(chan string)
	hashedFiles := make(chan DigestedFile)
	jobErrc := make(chan error, 1)

	var hashWg sync.WaitGroup
	var uploadWg sync.WaitGroup

	// Stage 1: Scan directories, sending file paths to foundFiles.
	go func() {
		defer close(foundFiles)
		for _, p := range paths {
			if err := ScanDir(ctx, p, foundFiles); err != nil {
				slog.Error("directory scanning failed", "error", err)
				select {
				case jobErrc <- err:
				default:
				}
				return
			}
		}
	}()

	// Stage 2: Submit hash jobs from foundFiles, then wait and close hashedFiles.
	go func() {
		defer func() {
			hashWg.Wait()
			close(hashedFiles)
		}()
		for path := range foundFiles {
			hashWg.Add(1)
			select {
			case c.hashCh <- hashJob{ctx: ctx, path: path, out: hashedFiles, errc: jobErrc, wg: &hashWg}:
			case <-ctx.Done():
				hashWg.Done()
				return
			}
		}
	}()

	// Stage 3: Submit upload jobs from hashedFiles, wait, close results, send error.
	go func() {
		for df := range hashedFiles {
			uploadWg.Add(1)
			select {
			case c.uploadCh <- uploadJob{ctx: ctx, file: df, out: results, errc: jobErrc, wg: &uploadWg}:
			case <-ctx.Done():
				uploadWg.Done()
				return
			}
		}
		uploadWg.Wait()
		close(results)
		select {
		case err := <-jobErrc:
			errc <- err
		default:
			errc <- nil
		}
	}()

	return results, errc
}

// Download downloads the given files concurrently.
// Returns a results channel and an error channel. The error channel
// receives the first error (or nil) after the results channel closes.
func (c *Client) Download(ctx context.Context, files []DigestedFile) (<-chan Result, <-chan error) {
	results := make(chan Result)
	errc := make(chan error, 1)
	jobErrc := make(chan error, 1)

	var downloadWg sync.WaitGroup

	go func() {
		for _, f := range files {
			downloadWg.Add(1)
			select {
			case c.downloadCh <- downloadJob{ctx: ctx, file: f, out: results, errc: jobErrc, wg: &downloadWg}:
			case <-ctx.Done():
				downloadWg.Done()
			}
		}
		downloadWg.Wait()
		close(results)
		select {
		case err := <-jobErrc:
			errc <- err
		default:
			errc <- nil
		}
	}()

	return results, errc
}

// Close shuts down persistent workers and closes the gRPC connection.
// Must be called after all operations have completed and results have been drained.
func (c *Client) Close() error {
	c.cancel()
	close(c.hashCh)
	close(c.uploadCh)
	close(c.downloadCh)
	c.wg.Wait()
	return c.conn.Close()
}

// dedupUpload uploads a file with deduplication: if the digest was already
// uploaded (by this client), it skips the upload. Concurrent uploads of the
// same digest are coalesced via singleflight.
func (c *Client) dedupUpload(f DigestedFile, buf []byte) (Result, error) {
	if _, ok := c.ulDone.Load(f.Digest); ok {
		return Result{Size: f.Size}, nil
	}
	_, err, _ := c.ulGroup.Do(f.Digest, func() (any, error) {
		err := uploadBlob(c.ctx, c.bsClient, defaultInstance, f, buf)
		if err == nil {
			c.ulDone.Store(f.Digest, struct{}{})
		}
		return nil, err
	})
	return Result{Size: f.Size}, err
}

// dedupDownload downloads a file with deduplication: if the digest was
// previously downloaded and the cached file's mtime is unchanged, it copies
// the cached file instead of downloading again. Concurrent downloads of the
// same digest are coalesced via singleflight.
func (c *Client) dedupDownload(f DigestedFile) error {
	// Check cache: reuse previously downloaded file if mtime unchanged.
	if v, ok := c.dlCache.Load(f.Digest); ok {
		entry := v.(cachedBlob)
		if info, err := os.Stat(entry.path); err == nil && info.ModTime().Equal(entry.mtime) {
			return copyFile(entry.path, f.Path)
		}
		c.dlCache.Delete(f.Digest)
	}

	// Singleflight: one download per digest, others wait and copy.
	result, err, _ := c.dlGroup.Do(f.Digest, func() (any, error) {
		if err := downloadFile(c.ctx, c.bsClient, f); err != nil {
			return nil, err
		}
		info, _ := os.Stat(f.Path)
		c.dlCache.Store(f.Digest, cachedBlob{path: f.Path, mtime: info.ModTime()})
		return f.Path, nil
	})
	if err != nil {
		return err
	}
	srcPath := result.(string)
	if srcPath != f.Path {
		return copyFile(srcPath, f.Path)
	}
	return nil
}
