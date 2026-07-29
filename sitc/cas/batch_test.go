// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"go.chromium.org/build/hashigo/digest"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/reapitest"
)

// newRemoteStore returns a Store backed by an in-process CAS server and a
// counter of gRPC calls the store makes to it. delay is added to every call
// on the client side, simulating the backend round-trip time.
func newRemoteStore(t *testing.T, delay time.Duration) (*Store, *reapitest.Fake, *atomic.Int64) {
	t.Helper()
	ctx := t.Context()
	var rpcs atomic.Int64
	unary := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		rpcs.Add(1)
		time.Sleep(delay)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
	stream := func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		rpcs.Add(1)
		time.Sleep(delay)
		return streamer(ctx, desc, cc, method, opts...)
	}
	fake := &reapitest.Fake{}
	client := reapitest.NewWithOption(ctx, t, fake, reapi.Option{ByteStreamReadThreshold: 2 << 20},
		grpc.WithUnaryInterceptor(unary), grpc.WithStreamInterceptor(stream))
	return NewStore(t.TempDir(), "", client, nil), fake, &rpcs
}

func checkBlobFile(t *testing.T, store *Store, ctx context.Context, d digest.Digest, want []byte) {
	t.Helper()
	p, err := store.FilePath(ctx, d.Hash, d.SizeBytes)
	if err != nil {
		t.Fatalf("FilePath(%s): %v", d, err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", p, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("blob %s content mismatch: got %d bytes, want %d bytes", d, len(got), len(want))
	}
}

func TestBatchFetchConcurrent(t *testing.T) {
	ctx := t.Context()
	// Demand must exceed the in-flight RPC cap by a wide margin for
	// batches to form (the eager conveyor reduces RPCs by roughly
	// workers/batchMaxInflight), and the round trip must be long enough
	// for the queue to build while calls are in flight.
	const (
		numBlobs = 512
		workers  = 16 * batchMaxInflight
	)
	store, fake, rpcs := newRemoteStore(t, 5*time.Millisecond)

	type blobInfo struct {
		d       digest.Digest
		content []byte
	}
	blobs := make([]blobInfo, numBlobs)
	for i := range blobs {
		content := fmt.Appendf(nil, "concurrent blob %d", i)
		d, err := fake.CAS.Put(digest.SHA256, content)
		if err != nil {
			t.Fatal(err)
		}
		blobs[i] = blobInfo{d: d, content: content}
	}
	rpcs.Store(0)

	var wg sync.WaitGroup
	work := make(chan blobInfo, numBlobs)
	for _, bl := range blobs {
		work <- bl
	}
	close(work)
	for range workers {
		wg.Go(func() {
			for bl := range work {
				checkBlobFile(t, store, ctx, bl.d, bl.content)
			}
		})
	}
	wg.Wait()

	// The conveyor coalesces the storm; without batching this would be
	// one RPC per blob. Allow generous headroom for scheduling variance.
	if got := rpcs.Load(); got > numBlobs/4 {
		t.Errorf("rpcs=%d for %d blobs; want <= %d (batching not effective)", got, numBlobs, numBlobs/4)
	}
}

func TestPrefetchAssemblesLazyBatch(t *testing.T) {
	ctx := t.Context()
	store, fake, rpcs := newRemoteStore(t, 0)

	const numBlobs = 64
	type blobInfo struct {
		d       digest.Digest
		content []byte
	}
	blobs := make([]blobInfo, numBlobs)
	for i := range blobs {
		content := fmt.Appendf(nil, "lazy blob %d", i)
		d, err := fake.CAS.Put(digest.SHA256, content)
		if err != nil {
			t.Fatal(err)
		}
		blobs[i] = blobInfo{d: d, content: content}
	}
	rpcs.Store(0)

	var wg sync.WaitGroup
	for _, bl := range blobs {
		wg.Go(func() {
			if err := store.Prefetch(ctx, bl.d.Hash, bl.d.SizeBytes); err != nil {
				t.Errorf("Prefetch(%s): %v", bl.d, err)
			}
		})
	}
	wg.Wait()

	// All prefetches arrive well inside the lazy assembly window, so
	// they must coalesce into very few calls (one, plus scheduling
	// stragglers).
	if got := rpcs.Load(); got > 4 {
		t.Errorf("rpcs=%d for %d lazy prefetches; want <= 4", got, numBlobs)
	}
	for _, bl := range blobs {
		checkBlobFile(t, store, ctx, bl.d, bl.content)
	}
}

func TestPrefetchPromotedByUrgentFetch(t *testing.T) {
	ctx := t.Context()
	store, fake, rpcs := newRemoteStore(t, 0)

	content := []byte("promoted blob")
	d, err := fake.CAS.Put(digest.SHA256, content)
	if err != nil {
		t.Fatal(err)
	}
	rpcs.Store(0)

	done := make(chan error, 1)
	go func() { done <- store.Prefetch(ctx, d.Hash, d.SizeBytes) }()
	// Let the prefetch reach the lazy queue; if it has not yet, the
	// urgent fetch below simply wins the race and the late prefetch
	// finds the blob on disk, which this test also accepts.
	time.Sleep(10 * time.Millisecond)

	t0 := time.Now()
	checkBlobFile(t, store, ctx, d, content)
	elapsed := time.Since(t0)

	// Promotion must dispatch the queued lazy fetch immediately instead
	// of letting the urgent caller sit out the lazy assembly window.
	if elapsed > batchLazyDelay/2 {
		t.Errorf("urgent fetch took %v; want well under the lazy window (%v)", elapsed, batchLazyDelay)
	}
	if err := <-done; err != nil {
		t.Errorf("Prefetch: %v", err)
	}
	if got := rpcs.Load(); got != 1 {
		t.Errorf("rpcs=%d; want 1 (shared fetch)", got)
	}
}

func TestBatchFetchMissingBlob(t *testing.T) {
	ctx := t.Context()
	store, fake, _ := newRemoteStore(t, 0)

	content := []byte("present blob")
	d, err := fake.CAS.Put(digest.SHA256, content)
	if err != nil {
		t.Fatal(err)
	}
	missing := digest.SHA256.FromBytes([]byte("this blob was never uploaded"))

	if _, err := store.FilePath(ctx, missing.Hash, missing.SizeBytes); err == nil {
		t.Errorf("FilePath(missing) succeeded; want error")
	}
	checkBlobFile(t, store, ctx, d, content)
}

func TestBatchFetchLargeBlob(t *testing.T) {
	ctx := t.Context()
	store, fake, _ := newRemoteStore(t, 0)

	// Larger than batchByteThreshold: must stream via ByteStream.
	content := bytes.Repeat([]byte("large-blob-content-"), 100000)
	if len(content) <= batchByteThreshold {
		t.Fatalf("test blob too small: %d", len(content))
	}
	d, err := fake.CAS.Put(digest.SHA256, content)
	if err != nil {
		t.Fatal(err)
	}
	checkBlobFile(t, store, ctx, d, content)
}

func TestBatchFetchEmptyBlob(t *testing.T) {
	ctx := t.Context()
	store, _, _ := newRemoteStore(t, 0)

	empty := digest.SHA256.FromBytes(nil)
	checkBlobFile(t, store, ctx, empty, nil)
}
