// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"go.chromium.org/build/hashigo/digest"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/reapitest"
)

// BenchmarkRemoteFetch measures a cold-store fetch wave against a real CAS
// gRPC server (reapitest wraps the kajiya blobstore): many concurrent
// FilePath calls for distinct small blobs, the pattern of a cold build on a
// virtual workspace. The injected per-RPC delay simulates the network round
// trip (0 = localhost, 500us = VPC, 50ms = cross-region RBE). rpcs/op shows
// how many round trips the wave needs; batching should collapse it.
func BenchmarkRemoteFetch(b *testing.B) {
	const (
		numBlobs = 1024
		blobSize = 4096
	)
	// The kajiya blobstore behind reapitest logs via slog; keep the
	// benchmark output parseable.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	type cfg struct {
		rtt     time.Duration
		workers int
	}
	var cfgs []cfg
	// workers=64 models blocking FUSE readers; workers=512 models the
	// prefetch pool, whose deep demand lets batches fill completely.
	for _, rtt := range []time.Duration{0, 500 * time.Microsecond, 50 * time.Millisecond} {
		for _, workers := range []int{64, 512} {
			cfgs = append(cfgs, cfg{rtt, workers})
		}
	}
	for _, tc := range cfgs {
		rtt, workers := tc.rtt, tc.workers
		b.Run(fmt.Sprintf("rtt=%s/workers=%d", rtt, workers), func(b *testing.B) {
			ctx := b.Context()
			var rpcs atomic.Int64
			delay := func() {
				rpcs.Add(1)
				if rtt > 0 {
					time.Sleep(rtt)
				}
			}
			unary := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
				delay()
				return invoker(ctx, method, req, reply, cc, opts...)
			}
			stream := func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
				delay()
				return streamer(ctx, desc, cc, method, opts...)
			}
			fake := &reapitest.Fake{}
			// Production sitc uses the flag defaults; the threshold routes
			// small blobs through BatchReadBlobs like the real daemon.
			client := reapitest.NewWithOption(ctx, b, fake, reapi.Option{ByteStreamReadThreshold: 2 << 20},
				grpc.WithUnaryInterceptor(unary), grpc.WithStreamInterceptor(stream))

			type blobInfo struct {
				hash string
				size int64
			}
			blobs := make([]blobInfo, numBlobs)
			for i := range blobs {
				content := make([]byte, blobSize)
				copy(content, fmt.Sprintf("remote-blob-%d-", i))
				d, err := fake.CAS.Put(digest.SHA256, content)
				if err != nil {
					b.Fatalf("Put: %v", err)
				}
				blobs[i] = blobInfo{hash: d.Hash, size: d.SizeBytes}
			}

			storeParent := b.TempDir()
			var storeSeq int
			for b.Loop() {
				b.StopTimer()
				storeSeq++
				root := filepath.Join(storeParent, fmt.Sprintf("cas%06d", storeSeq))
				if err := os.MkdirAll(root, 0755); err != nil {
					b.Fatalf("MkdirAll: %v", err)
				}
				store := NewStore(root, "", client, nil)
				rpcs.Store(0)
				b.StartTimer()

				var wg sync.WaitGroup
				work := make(chan blobInfo, numBlobs)
				for _, bl := range blobs {
					work <- bl
				}
				close(work)
				errc := make(chan error, workers)
				for range workers {
					wg.Go(func() {
						for bl := range work {
							if _, err := store.FilePath(ctx, bl.hash, bl.size); err != nil {
								errc <- err
								return
							}
						}
					})
				}
				wg.Wait()
				select {
				case err := <-errc:
					b.Fatalf("FilePath: %v", err)
				default:
				}

				b.StopTimer()
				b.ReportMetric(float64(rpcs.Load()), "rpcs/op")
				if err := os.RemoveAll(root); err != nil {
					b.Fatalf("RemoveAll: %v", err)
				}
				b.StartTimer()
			}
			b.ReportMetric(numBlobs, "blobs/op")
		})
	}
}
