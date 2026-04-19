// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	log "github.com/golang/glog"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	xsemaphore "golang.org/x/sync/semaphore"
	bpb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/reapi/bytestreamio"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/retry"
	"go.chromium.org/build/siso/runtimex"
	"go.chromium.org/build/siso/sync/semaphore"
)

// FileSemaphore limits concurrent file access to create BatchUpdateBlobgs to protect from runtime thread exhaustion.
var FileSemaphore = semaphore.New("reapi-cas-file", runtimex.NumCPU())

const (
	// defaultBatchUpdateByteLimit is bytes limit for cas BatchUpdateBlobs.
	defaultBatchUpdateByteLimit = 4 * 1024 * 1024

	// batchBlobUploadLimit is max number of blobs in BatchUpdateBlobs.
	batchBlobUploadLimit = 1000
)

func selectCompressor(serverSupported []rpb.Compressor_Value) rpb.Compressor_Value {
	if len(serverSupported) == 0 {
		// No compressor support.
		return rpb.Compressor_IDENTITY
	}
	for _, c := range []rpb.Compressor_Value{
		rpb.Compressor_ZSTD,
		rpb.Compressor_DEFLATE,
		rpb.Compressor_IDENTITY,
	} {
		if slices.Contains(serverSupported, c) {
			return c
		}
	}
	return rpb.Compressor_IDENTITY
}

type uploadOp struct {
	ch  chan struct{}
	err error
}

func newUploadOp() *uploadOp {
	return &uploadOp{
		ch:  make(chan struct{}),
		err: errUploadNotFinished,
	}
}

func (u *uploadOp) done(err error) {
	u.err = err
	close(u.ch)
}

func (u *uploadOp) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-u.ch:
		return u.err
	}
}

var (
	errUploadNotFinished = errors.New("upload not finished")
	errUploadNoResponse  = errors.New("upload no response")
)

func (c *Client) useCompressedBlob(d digest.Digest) bool {
	if c.opt.compressor == rpb.Compressor_IDENTITY {
		return false
	}
	return d.SizeBytes >= c.opt.CompressedBlob
}

// getCompressor returns a compressor for ByteStream Read/Write APIs.
func (c *Client) getCompressor() rpb.Compressor_Value {
	return c.opt.compressor
}

// resourceName constructs a resource name for reading the blob identified by the digest.
// For uncompressed blob. the format is
//
//	`{instance_name}/blobs/{hash}/{size}`
//
// For compressed blob, the format is
//
//	`{instance_name}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}`
//
// See also the API document.
// https://github.com/bazelbuild/remote-apis/blob/64cc5e9e422c93e1d7f0545a146fd84fcc0e8b47/build/bazel/remote/execution/v2/remote_execution.proto#L285-L292
func (c *Client) resourceName(d digest.Digest) string {
	if c.useCompressedBlob(d) {
		return path.Join(c.opt.Instance, "compressed-blobs",
			strings.ToLower(c.getCompressor().String()),
			d.Hash, strconv.FormatInt(d.SizeBytes, 10))
	}
	return path.Join(c.opt.Instance, "blobs", d.Hash, strconv.FormatInt(d.SizeBytes, 10))
}

// compressedBufPool pools bytes.Buffer instances used to read compressed
// data from the ByteStream before passing it to DecodeAll.
var compressedBufPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

// decompressedBufPool pools []byte slices used for DecodeAll output.
// Buffers are returned to the pool when the caller closes the reader.
var decompressedBufPool sync.Pool

func getDecompressedBuf(size int64) []byte {
	if v := decompressedBufPool.Get(); v != nil {
		b := v.([]byte)
		if int64(cap(b)) >= size {
			return b[:0]
		}
		// Pool entry is too small for this blob; let GC reclaim it
		// rather than recycle and force the caller to grow.
	}
	return make([]byte, 0, size)
}

// readAndDecompress reads all data from r and decompresses if the blob
// uses compressed transport. The caller provides dst for the output.
func (c *Client) readAndDecompress(r io.Reader, d digest.Digest, dst []byte) ([]byte, error) {
	if int64(cap(dst)) < d.SizeBytes {
		dst = make([]byte, 0, d.SizeBytes)
	}
	return c.readAndDecompressInto(r, d, dst)
}

// readAndDecompressInto reads the blob from r into dst. The caller
// guarantees cap(dst) >= d.SizeBytes. On success the returned slice
// has len == d.SizeBytes and the same backing array as dst. Use this
// when the destination storage is fixed (e.g. an mmap'd file) and
// reallocation must not occur.
func (c *Client) readAndDecompressInto(r io.Reader, d digest.Digest, dst []byte) ([]byte, error) {
	if int64(cap(dst)) < d.SizeBytes {
		return dst[:0], fmt.Errorf("readAndDecompressInto: dst cap=%d < size=%d", cap(dst), d.SizeBytes)
	}
	dst = dst[:0]
	if c.useCompressedBlob(d) && c.getCompressor() == rpb.Compressor_ZSTD {
		cbuf := compressedBufPool.Get().(*bytes.Buffer)
		cbuf.Reset()
		// Pre-size to half the decompressed size as a guess at the
		// compressed payload; most blobs compress better than 2:1 so
		// cbuf.ReadFrom rarely regrows. Pre-sizing to full SizeBytes
		// looks appealing but allocates ~2x more on net because pool
		// turnover forces a fresh grow per acquire.
		cbuf.Grow(int(d.SizeBytes / 2))
		_, err := cbuf.ReadFrom(r)
		if err != nil {
			compressedBufPool.Put(cbuf)
			return dst, err
		}
		// zstd.DecodeAll reallocates when cap(dst)-len(dst) <
		// FrameContentSize. dst has cap == d.SizeBytes == content
		// size, so the returned slice shares dst's backing array.
		result, err := c.zstdDecoder.DecodeAll(cbuf.Bytes(), dst)
		compressedBufPool.Put(cbuf)
		return result, err
	}
	// Uncompressed or non-zstd: read directly into dst.
	buf := dst[:d.SizeBytes]
	_, err := io.ReadFull(r, buf)
	if err != nil {
		return buf, err
	}
	// Drain to EOF so grpc sees a clean stream close, not Canceled,
	// when the caller's context is cancelled after return. REAPI
	// ByteStream.Read sends exactly SizeBytes then EOF, so this is
	// normally a single Read returning 0, io.EOF. Bounded by
	// defaultStreamDrainTimeout; with nil cancel, a timed-out drain
	// goroutine terminates when the caller's deferred stream-context
	// cancel fires (guaranteed in every caller of readAndDecompress).
	drainStream(defaultStreamDrainTimeout, nil, func() {
		io.Copy(io.Discard, r)
	})
	return buf, nil
}

// Get fetches the content of blob from CAS by digest.
// For small blobs, it uses BatchReadBlobs.
// For large blobs, it uses Read method of the ByteStream API
func (c *Client) Get(ctx context.Context, d digest.Digest, name string) ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("reapi is not configured")
	}
	if d.SizeBytes == 0 {
		return nil, nil
	}

	ctx, span := trace.NewSpan(ctx, "reapi-get")
	defer span.Close(nil)
	span.SetAttr("sizebytes", d.SizeBytes)

	if d.SizeBytes < c.opt.ByteStreamReadThreshold {
		return c.getWithBatchReadBlobs(ctx, d, name)
	}
	return c.getWithByteStream(ctx, d, name)
}

// getWithBatchReadBlobs fetches the content of blob using BatchReadBlobs rpc of CAS.
func (c *Client) getWithBatchReadBlobs(ctx context.Context, d digest.Digest, name string) ([]byte, error) {
	started := time.Now()
	if log.V(1) {
		clog.Infof(ctx, "getWithBatchReadBlobs %s", d)
	}
	casClient := rpb.NewContentAddressableStorageClient(c.casConn)
	var resp *rpb.BatchReadBlobsResponse
	err := retry.Do(ctx, func() error {
		var err error
		resp, err = casClient.BatchReadBlobs(ctx, &rpb.BatchReadBlobsRequest{
			InstanceName: c.opt.Instance,
			Digests:      []*rpb.Digest{d.Proto()},
		})
		return err
	})
	if err != nil {
		c.m.ReadDone(0, err)
		return nil, fmt.Errorf("failed to read blobs %s for %s in %s: %w", d, name, time.Since(started), err)
	}
	if len(resp.Responses) != 1 {
		c.m.ReadDone(0, err)
		return nil, fmt.Errorf("failed to read blobs %s for %s in %s: responses=%d", d, name, time.Since(started), len(resp.Responses))
	}
	c.m.ReadDone(len(resp.Responses[0].Data), err)
	if int64(len(resp.Responses[0].Data)) != d.SizeBytes {
		return nil, fmt.Errorf("failed to read blobs %s for %s in %s: size mismatch got=%d", d, name, time.Since(started), len(resp.Responses[0].Data))
	}
	return resp.Responses[0].Data, nil
}

// GetMulti fetches multiple blobs in batched BatchReadBlobs RPCs.
// Blobs too large for batch (>= byteLimit) are silently skipped; the
// caller should fall back to per-file download for those.
// Returns partial results on per-blob or per-batch errors.
//
// The returned []byte slices ALIAS into gRPC receive buffers and are
// only valid until release is called. Callers must invoke release once
// they finish consuming the bytes; release is safe to call exactly
// once and is always non-nil (a no-op when no buffers were retained).
func (c *Client) GetMulti(ctx context.Context, digests []digest.Digest) (map[digest.Digest][]byte, func(), error) {
	if c == nil {
		return nil, func() {}, fmt.Errorf("reapi is not configured")
	}
	ctx, span := trace.NewSpan(ctx, "reapi-get-multi")
	defer span.Close(nil)
	span.SetAttr("digests", len(digests))

	byteLimit := int64(defaultBatchUpdateByteLimit)
	if max := c.capabilities.GetCacheCapabilities().GetMaxBatchTotalSizeBytes(); max > 0 {
		byteLimit = max
	}

	// Only batch small blobs. Large ones are left for the caller to handle.
	smalls, _ := separateBlobs(c.opt.Instance, digests, byteLimit)
	if len(smalls) == 0 {
		return nil, func() {}, nil
	}

	// Use server's max_batch_total_size_bytes as the response size limit.
	// This is safe because we also set MaxCallRecvMsgSize on the RPC.
	responseLimit := byteLimit
	if responseLimit < int64(defaultBatchUpdateByteLimit) {
		responseLimit = int64(defaultBatchUpdateByteLimit)
	}
	batches := createBatchReadBlobsRequests(c.opt.Instance, smalls, responseLimit)

	clog.Infof(ctx, "GetMulti: %d digests -> %d small -> %d batches (byteLimit=%d)", len(digests), len(smalls), len(batches), byteLimit)
	// Allow gRPC responses up to the server's batch limit + overhead.
	maxRecv := grpc.MaxCallRecvMsgSize(int(byteLimit) + 1024*1024)
	// Force the zero-copy codec for these calls so r.Data aliases into
	// the gRPC receive buffer instead of being freshly allocated by
	// proto.Unmarshal. The receive buffers are returned to gRPC's pool
	// when release() runs (after all callers consume r.Data).
	codec := grpc.ForceCodecV2(newBatchReadBlobsCodec())

	result := make(map[digest.Digest][]byte, len(smalls))
	var mu sync.Mutex
	casClient := rpb.NewContentAddressableStorageClient(c.casConn)

	// Track responses whose wire buffers must be freed by release().
	var heldMu sync.Mutex
	var held []*rpb.BatchReadBlobsResponse

	// Fetch batches in parallel.
	var wg sync.WaitGroup
	for i, batch := range batches {
		wg.Add(1)
		go func(i int, batch *rpb.BatchReadBlobsRequest) {
			defer wg.Done()
			batchStart := time.Now()
			var resp *rpb.BatchReadBlobsResponse
			err := retry.Do(ctx, func() error {
				var err error
				resp, err = casClient.BatchReadBlobs(ctx, batch, maxRecv, codec)
				return err
			})
			if err != nil {
				clog.Warningf(ctx, "GetMulti batch %d/%d failed (%d digests, %s): %v", i+1, len(batches), len(batch.Digests), time.Since(batchStart), err)
				// retry.Do may have left a partial resp in the codec
				// registry; release it to avoid leaking the buffer.
				releaseBatchReadBlobsResponse(resp)
				return
			}
			clog.Infof(ctx, "GetMulti batch %d/%d: %d digests in %s", i+1, len(batches), len(batch.Digests), time.Since(batchStart))
			heldMu.Lock()
			held = append(held, resp)
			heldMu.Unlock()
			for _, r := range resp.Responses {
				d := digest.FromProto(r.Digest)
				st := status.FromProto(r.GetStatus())
				if st.Code() != codes.OK {
					clog.Warningf(ctx, "GetMulti blob %s: %v", d, st.Err())
					continue
				}
				if int64(len(r.Data)) != d.SizeBytes {
					clog.Warningf(ctx, "GetMulti blob %s: size mismatch got=%d", d, len(r.Data))
					continue
				}
				mu.Lock()
				result[d] = r.Data
				mu.Unlock()
				c.m.ReadDone(len(r.Data), nil)
			}
		}(i, batch)
	}
	wg.Wait()
	span.SetAttr("fetched", len(result))
	release := func() {
		for _, resp := range held {
			releaseBatchReadBlobsResponse(resp)
		}
	}
	return result, release, nil
}

// createBatchReadBlobsRequests splits digests into BatchReadBlobs sub-requests.
// The response contains the actual blob data, so we limit by estimated
// response size (sum of SizeBytes) to stay within gRPC max receive message
// size (4MB default).
func createBatchReadBlobsRequests(instance string, digests []digest.Digest, responseLimit int64) []*rpb.BatchReadBlobsRequest {
	var batches []*rpb.BatchReadBlobsRequest

	var currentDigests []*rpb.Digest
	var currentResponseSize int64

	for _, d := range digests {
		if len(currentDigests) >= batchBlobUploadLimit || (currentResponseSize+d.SizeBytes > responseLimit && len(currentDigests) > 0) {
			batches = append(batches, &rpb.BatchReadBlobsRequest{
				InstanceName: instance,
				Digests:      currentDigests,
			})
			currentDigests = nil
			currentResponseSize = 0
		}
		currentDigests = append(currentDigests, d.Proto())
		currentResponseSize += d.SizeBytes
	}
	if len(currentDigests) > 0 {
		batches = append(batches, &rpb.BatchReadBlobsRequest{
			InstanceName: instance,
			Digests:      currentDigests,
		})
	}
	return batches
}

// Watchdog budgets for a single ByteStream.Read attempt. If no bytes
// are observed on the reader within the applicable budget, the
// attempt's context is cancelled with codes.Aborted so retry.Do opens
// a new stream, typically on a different subchannel. Without this, a
// wedged stream can hold up the build for the full 10-minute per-blob
// caller deadline (digest.ContextWithTimeout).
//
// The two budgets cover different failure modes:
//
//   - firstByteTimeout: time from arm to the first byte. A healthy
//     GFE returns the first byte well under a second; 5s is
//     conservative for a build where starting a download is on the
//     critical path.
//   - stallTimeout: inter-byte gap once the stream is flowing. Larger
//     than firstByteTimeout because legitimate pauses (congestion,
//     peer GC) can exceed a few seconds on a live stream.
//
// Observed on chrome cache-warm: ~0.02% of ByteStream.Reads stall past
// 120s on a single-IP DNS moment, stopping pipeline progress.
const (
	firstByteTimeout = 5 * time.Second
	stallTimeout     = 15 * time.Second
)

// progressReader counts bytes read through it. atomic.Int64 is enough;
// the watchdog only compares snapshots, not individual Read results.
type progressReader struct {
	r     io.Reader
	bytes atomic.Int64
}

func (pr *progressReader) Read(p []byte) (int, error) {
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.bytes.Add(int64(n))
	}
	return n, err
}

// startReadWatchdog wraps r with an inactivity watchdog that arms
// immediately. It covers two failure modes with distinct budgets:
//
//  1. Pre-first-byte: if no byte is observed within firstByteBudget,
//     fire. One tick is enough because the baseline is unambiguous
//     (bytes = 0).
//  2. Mid-stream: once at least one byte has flowed, fire when two
//     consecutive polls spaced by stallBudget see the same byte
//     count.
//
// On fire, the attempt's ctx is cancelled with codes.Aborted, which
// retriableError treats as retryable. If the StatsHandler exposes
// AddEvent, the event is counted.
//
// firstByteBudget and stallBudget are parameters (not the package
// constants) so tests can run the watchdog in sub-second time without
// touching shared state. Production callers pass firstByteTimeout and
// stallTimeout.
//
// Returns the wrapped reader; the caller must ensure the watchdog
// goroutine can exit by cancelling ctx after Read completes.
func (c *Client) startReadWatchdog(ctx context.Context, cancelCause context.CancelCauseFunc, r io.Reader, d digest.Digest, firstByteBudget, stallBudget time.Duration) *progressReader {
	pr := &progressReader{r: r}
	go func() {
		var prevBytes int64
		for {
			// While we have not seen any bytes yet, use the tighter
			// first-byte budget; once bytes have started flowing, fall
			// back to the larger stall budget for inter-byte gaps.
			wait := stallBudget
			if prevBytes == 0 {
				wait = firstByteBudget
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			b := pr.bytes.Load()
			if b == prevBytes {
				var msg string
				if b == 0 {
					msg = fmt.Sprintf("ByteStream.Read %s stalled: no first byte in %s",
						d, firstByteBudget)
				} else {
					msg = fmt.Sprintf("ByteStream.Read %s stalled: no bytes in %s (bytes=%d of %d)",
						d, stallBudget, b, d.SizeBytes)
				}
				cancelCause(status.Error(codes.Aborted, msg))
				return
			}
			prevBytes = b
		}
	}()
	return pr
}

// getWithByteStream fetches the content of blob using the ByteStream API
func (c *Client) getWithByteStream(ctx context.Context, d digest.Digest, name string) ([]byte, error) {
	started := time.Now()
	resourceName := c.resourceName(d)
	if log.V(1) {
		clog.Infof(ctx, "getWithByteStream %s resourceName=%s", d, resourceName)
	}
	buf := make([]byte, d.SizeBytes)
	err := retry.Do(ctx, func() error {
		// Per-blob caller timeout (10 min minimum, scaled by size).
		ctx, cancel := digest.ContextWithTimeout(ctx, d)
		defer cancel()
		// Layer an inactivity watchdog on top. When the watchdog fires
		// it cancels with codes.Aborted; retriableError treats Aborted
		// as retryable, so retry.Do opens a fresh stream.
		ctx, cancelCause := context.WithCancelCause(ctx)
		defer cancelCause(nil)

		r, err := bytestreamio.Open(ctx, bpb.NewByteStreamClient(c.casConn), resourceName)
		if err != nil {
			c.m.ReadDone(0, err)
			return err
		}
		defer r.Close()
		pr := c.startReadWatchdog(ctx, cancelCause, r, d, firstByteTimeout, stallTimeout)
		buf, err = c.readAndDecompress(pr, d, make([]byte, 0, d.SizeBytes))
		c.m.ReadDone(len(buf), err)
		if err != nil {
			// If the watchdog tripped, the gRPC error surfaces as
			// Canceled but the real cause is the Aborted we set.
			// Replace so retry.Do sees Aborted and retries.
			if cause := context.Cause(ctx); cause != nil && status.Code(cause) == codes.Aborted {
				return cause
			}
		}
		return err
	})
	if err != nil {
		return buf, fmt.Errorf("failed to read stream %s for %s in %s: %w", d, name, time.Since(started), err)
	}
	return buf, nil
}

// Missing returns digests of missing blobs.
func (c *Client) Missing(ctx context.Context, blobs []digest.Digest) ([]digest.Digest, error) {
	blobspb := make([]*rpb.Digest, 0, len(blobs))
	for _, b := range blobs {
		blobspb = append(blobspb, b.Proto())
	}
	cas := rpb.NewContentAddressableStorageClient(c.casConn)

	var ret []digest.Digest
	for len(blobspb) > 0 {
		var remain []*rpb.Digest
		// limit *rpb.FindMissingBlobsRequest size under 4MB.
		// each digest is sha256 64 bytes + size 4 bytes.
		// 48k is sufficiently large that would never exceeds 4MB.
		const maxBlobs = 48 * 1024
		if len(blobspb) > maxBlobs {
			remain = blobspb[maxBlobs:]
			blobspb = blobspb[:maxBlobs]
		}
		var resp *rpb.FindMissingBlobsResponse
		// TODO(b/328332495): grpc should retry by service config?
		err := retry.Do(ctx, func() error {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			var err error
			resp, err = cas.FindMissingBlobs(ctx, &rpb.FindMissingBlobsRequest{
				InstanceName: c.opt.Instance,
				BlobDigests:  blobspb,
			})
			c.m.OpsDone(err)
			return err
		})
		if status.Code(err) == codes.DeadlineExceeded {
			// consider blobs are missing and try uploading.
			// uploading may detect they already exist in CAS.
			for _, b := range blobspb {
				ret = append(ret, digest.FromProto(b))
			}
		} else if err != nil {
			return nil, fmt.Errorf("find missing: %w", err)
		} else {
			for _, b := range resp.GetMissingBlobDigests() {
				ret = append(ret, digest.FromProto(b))
			}
		}
		blobspb = remain
	}
	return ret, nil
}

// UploadAll uploads all blobs specified in ds that are still missing in the CAS.
func (c *Client) UploadAll(ctx context.Context, ds *digest.Store) (numUploaded int, err error) {
	if c.casConn == nil {
		return 0, status.Error(codes.FailedPrecondition, "conn is not configured")
	}

	ctx, span := trace.NewSpan(ctx, "upload-all")
	defer span.Close(nil)
	blobs := ds.List()
	span.SetAttr("blobs", len(blobs))

	// First, partition the "blobs" list into three possible cases.
	newBlobs := make(map[digest.Digest]*uploadOp)
	pendingBlobs := make(map[digest.Digest]*uploadOp)
	skippedBlobs := 0
	for _, d := range blobs {
		uop, loaded := c.knownDigests.LoadOrStore(d, newUploadOp())
		if loaded {
			switch v := uop.(type) {
			case bool:
				// Case 1: This blob is already present in the CAS, we're done.
				skippedBlobs++
			case *uploadOp:
				// Case 2: We need to wait for another thread to upload this blob.
				pendingBlobs[d] = v
			default:
				panic(fmt.Sprintf("unknown type %T", v))
			}
			continue
		}
		// Case 3: We need to upload this blob after confirming that it's missing.
		newBlobs[d] = uop.(*uploadOp)
	}
	var foundBlobs map[digest.Digest]bool
	var durFindMissing time.Duration
	var durUpload time.Duration
	var durWaitPending time.Duration
	defer func() {
		for d, uop := range newBlobs {
			if uop.err == nil {
				// uop.done(nil) was called
				c.knownDigests.CompareAndSwap(d, uop, true)
				continue
			}
			var s string
			if data, ok := ds.Get(d); ok {
				s = data.String()
			} else {
				s = d.String()
			}
			if errors.Is(uop.err, errUploadNotFinished) {
				// uop.done(err) is not called
				if err != nil {
					uop.err = err
				}
				clog.Warningf(ctx, "upload %s not finished: %v", s, err)
				close(uop.ch)
			} else {
				// uop.done(err) was called with non-nil err.
				clog.Warningf(ctx, "upload %s failed: %v", s, uop.err)
			}
			// forget this digest, so next will try to upload again.
			c.knownDigests.CompareAndDelete(d, uop)
		}
		clog.Infof(ctx, "upload all: blobs=%d -> {uploaded=%d, found=%d, pending=%d, skipped=%d}, timing: {find_missing=%s, upload=%s, wait_pending=%s}: %v",
			len(blobs), len(newBlobs), len(foundBlobs), len(pendingBlobs), skippedBlobs,
			durFindMissing.Round(time.Microsecond),
			durUpload.Round(time.Microsecond),
			durWaitPending.Round(time.Microsecond),
			err)
	}()

	span.SetAttr("upload", len(newBlobs))
	span.SetAttr("pending", len(pendingBlobs))
	span.SetAttr("skipped", skippedBlobs)

	// For all "new" blobs, use FindMissingBlobs to ask the remote CAS which of them are
	// really still missing - they might already be present and we just don't know about it yet.
	var missingBlobs []digest.Digest
	if len(newBlobs) > 0 {
		t := time.Now()
		newBlobDigests := make([]digest.Digest, 0, len(newBlobs))
		foundBlobs = make(map[digest.Digest]bool, len(newBlobs))
		for d := range newBlobs {
			newBlobDigests = append(newBlobDigests, d)
			foundBlobs[d] = true
		}
		missingBlobs, err = c.Missing(ctx, newBlobDigests)
		if err != nil {
			for _, v := range newBlobs {
				v.done(err)
			}
			return 0, err
		}
		// All "new" blobs that the remote CAS did *not* report as missing are by inverse confirmed
		// to be present, so we can memoize this in the knownDigests map and notify any other
		// threads waiting for them.
		for _, d := range missingBlobs {
			delete(foundBlobs, d)
		}
		for d := range foundBlobs {
			c.knownDigests.CompareAndSwap(d, newBlobs[d], true)
			newBlobs[d].done(nil)
			delete(newBlobs, d)
		}
		span.SetAttr("missing", len(missingBlobs))
		span.SetAttr("founds", len(foundBlobs))
		durFindMissing = time.Since(t)
	}

	// Let's upload the blobs that we know are still missing.
	if len(missingBlobs) > 0 {
		t := time.Now()
		numUploaded, err = c.upload(ctx, ds, missingBlobs, newBlobs)
		if err != nil {
			return numUploaded, fmt.Errorf("upload: %w", err)
		}
		span.SetAttr("uploaded", numUploaded)
		durUpload = time.Since(t)
	}

	// Finally, wait for any blobs that are being uploaded by other threads, before we return.
	if len(pendingBlobs) > 0 {
		t := time.Now()
		for d, uop := range pendingBlobs {
			if err := uop.wait(ctx); err != nil {
				return numUploaded, fmt.Errorf("wait for digest=%s: %w", d, err)
			}
		}
		durWaitPending = time.Since(t)
	}

	return numUploaded, err
}

// CheckWritable checks reapi instance writable permission.
func (c *Client) CheckWritable(ctx context.Context) error {
	defer trace.Begin(ctx, "reapi.CheckWritable").End()
	if c.casConn == nil {
		return status.Error(codes.FailedPrecondition, "conn is not configured")
	}
	data := digest.FromBytes("empty", nil)
	ds := digest.NewStore()
	ds.Set(data)
	blobs := []digest.Digest{data.Digest()}
	uploads := map[digest.Digest]*uploadOp{
		data.Digest(): newUploadOp(),
	}
	_, err := c.upload(ctx, ds, blobs, uploads)
	if err != nil {
		return fmt.Errorf("failed to check writable: %w", err)
	}
	return nil
}

var errBlobNotInReq = errors.New("blob not in request")

type missingBlob struct {
	Digest digest.Digest
	Err    error
}

type missingBlobs struct {
	mu    sync.Mutex
	blobs []missingBlob
}

func (m *missingBlobs) append(mb missingBlob) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blobs = append(m.blobs, mb)
}

func (m *missingBlobs) Size() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.blobs)
}

func (m *missingBlobs) get() []missingBlob {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.blobs
}

type missingError struct {
	Blobs []missingBlob
}

func (e missingError) Error() string {
	return fmt.Sprintf("missing %d blobs", len(e.Blobs))
}

// upload uploads blobs in digest stores.
func (c *Client) upload(ctx context.Context, ds *digest.Store, blobs []digest.Digest, uploads map[digest.Digest]*uploadOp) (int, error) {
	ctx, span := trace.NewSpan(ctx, "upload")
	defer span.Close(nil)

	byteLimit := int64(defaultBatchUpdateByteLimit)
	c.mu.Lock()
	if max := c.capabilities.GetCacheCapabilities().GetMaxBatchTotalSizeBytes(); max > 0 {
		byteLimit = max
	}
	c.mu.Unlock()

	// Separate small blobs and large blobs because they are going to use different RPCs.
	smalls, larges := separateBlobs(c.opt.Instance, blobs, byteLimit)
	clog.Infof(ctx, "upload by batch %d out of %d", len(smalls), len(blobs))
	span.SetAttr("small", len(smalls))
	span.SetAttr("large", len(larges))

	// Upload small blobs with BatchUpdateBlobs rpc.
	var missing missingError
	if len(smalls) > 0 {
		missingBlobs, err := c.uploadWithBatchUpdateBlobs(ctx, smalls, uploads, ds, byteLimit)
		if err != nil {
			return 0, fmt.Errorf("upload batch: %w", err)
		}
		missing.Blobs = missingBlobs
	}

	// Upload large blobs with ByteStream API.
	if len(larges) > 0 {
		missingBlobs := c.uploadWithByteStream(ctx, larges, uploads, ds)
		missing.Blobs = append(missing.Blobs, missingBlobs...)
	}

	if len(missing.Blobs) > 0 {
		return len(blobs) - len(missing.Blobs), missing
	}
	return len(blobs), nil
}

// separateBlobs separates blobs to two groups.
// One group is for small blobs that can fit in BatchUpdateBlobsRequest, and the other is for large blobs.
func separateBlobs(instance string, blobs []digest.Digest, byteLimit int64) (smalls, larges []digest.Digest) {
	if len(blobs) == 0 {
		return nil, nil
	}
	sort.Slice(blobs, func(i, j int) bool {
		return blobs[i].SizeBytes < blobs[j].SizeBytes
	})
	// The original implementation allocated a per-call dummy
	// BatchUpdateBlobsRequest with a 4 MB scratch byte slice so that
	// proto.Size could measure the wire size. The byte slice was never
	// written to; only its length mattered. Computing the wire size
	// directly avoids that allocation entirely (~18 GB across a chrome
	// cache-warm build).
	instanceOverhead := singleBlobBatchHeaderSize(instance)
	i := sort.Search(len(blobs), func(i int) bool {
		if blobs[i].SizeBytes >= byteLimit {
			return true
		}
		return int64(instanceOverhead+singleBlobRequestSize(blobs[i])) >= byteLimit
	})
	if i < len(blobs) {
		return blobs[:i], blobs[i:]
	}
	return blobs, nil
}

// singleBlobBatchHeaderSize returns the wire size of the InstanceName
// field of a BatchUpdateBlobsRequest. This is constant across blobs in
// a single separateBlobs call.
func singleBlobBatchHeaderSize(instance string) int {
	return protowire.SizeTag(1) + protowire.SizeBytes(len(instance))
}

// singleBlobRequestSize returns the wire size of one repeated
// `requests = 2` entry on a BatchUpdateBlobsRequest containing the
// given blob.
//
// proto3 omits default-zero scalar fields on the wire, so SizeBytes=0
// drops both `Digest.size_bytes` and `Request.data` from the
// computation. Compressor defaults to NONE = 0 and is also omitted.
func singleBlobRequestSize(d digest.Digest) int {
	digestBody := protowire.SizeTag(1) + protowire.SizeBytes(len(d.Hash))
	if d.SizeBytes != 0 {
		digestBody += protowire.SizeTag(2) + protowire.SizeVarint(uint64(d.SizeBytes))
	}
	reqBody := protowire.SizeTag(1) + protowire.SizeBytes(digestBody)
	if d.SizeBytes != 0 {
		reqBody += protowire.SizeTag(2) + protowire.SizeBytes(int(d.SizeBytes))
	}
	return protowire.SizeTag(2) + protowire.SizeBytes(reqBody)
}

// uploadWithBatchUpdateBlobs uploads blobs using BatchUpdateBlobs RPC.
// The blobs will be bundled into multiple batches that fit in the size limit.
func (c *Client) uploadWithBatchUpdateBlobs(ctx context.Context, digests []digest.Digest, uploads map[digest.Digest]*uploadOp, ds *digest.Store, byteLimit int64) ([]missingBlob, error) {
	blobReqs, missingBlobs := blobsToUpload(ctx, digests, ds, byteLimit)

	// Bundle the blobs to multiple batch requests.
	batchReqs := createBatchUpdateBlobsRequests(c.opt.Instance, blobReqs, byteLimit, batchBlobUploadLimit)
	casClient := rpb.NewContentAddressableStorageClient(c.casConn)

	// TODO(b/273884978): It may be worth trying to send the batch requests in parallel.
	for batchReq := range batchReqs {
		var batchResp *rpb.BatchUpdateBlobsResponse
		checkBlobs := make(map[digest.Digest]bool)
		for _, req := range batchReq.Requests {
			checkBlobs[digest.FromProto(req.Digest)] = true
		}
		// TODO(b/328332495): grpc should retry by service config?
		err := retry.Do(ctx, func() error {
			var err error
			batchResp, err = casClient.BatchUpdateBlobs(ctx, batchReq)
			return err
		})
		if err != nil {
			c.m.WriteDone(0, err)
			return nil, status.Errorf(status.Code(err), "batch update blobs: %v", err)
		}

		for _, res := range batchResp.Responses {
			blob := digest.FromProto(res.Digest)
			delete(checkBlobs, blob)
			data, ok := ds.Get(blob)
			if !ok {
				clog.Warningf(ctx, "Not found %s in store", blob)
				missingBlobs.append(missingBlob{
					Digest: blob,
					Err:    errBlobNotInReq,
				})
				continue
			}
			st := status.FromProto(res.GetStatus())
			if st.Code() != codes.OK {
				clog.Warningf(ctx, "Failed to batch-update %s: %v", data, st)
				err := status.Errorf(st.Code(), "batch update blobs: %v", res.Status)
				missingBlobs.append(missingBlob{
					Digest: blob,
					Err:    err,
				})
				c.m.WriteDone(int(res.Digest.SizeBytes), err)
				uploads[blob].done(err)
				continue
			}
			clog.Infof(ctx, "uploaded in batch: %s", data)
			c.m.WriteDone(int(res.Digest.SizeBytes), nil)
			uploads[blob].done(nil)
		}
		clog.Infof(ctx, "upload by batch %d->%d blobs (noresp:%d) (missing:%d)", len(batchReq.Requests), len(batchResp.Responses), len(checkBlobs), missingBlobs.Size())
		if len(checkBlobs) > 0 {
			// check again if digest is missing in batchResp.
			checks := slices.Collect(maps.Keys(checkBlobs))
			clog.Warningf(ctx, "batch no response for %s", checks)
			missings, err := c.Missing(ctx, checks)
			if err != nil {
				clog.Warningf(ctx, "recheck missing %s: %v", checks, err)
				for _, d := range checks {
					uploads[d].done(err)
					missingBlobs.append(missingBlob{
						Digest: d,
						Err:    err,
					})
				}
			} else {
				for _, d := range missings {
					clog.Warningf(ctx, "recheck missing %s: not uploaded", d)
					uploads[d].done(errUploadNoResponse)
					missingBlobs.append(missingBlob{
						Digest: d,
						Err:    errUploadNoResponse,
					})
					delete(checkBlobs, d)
				}
				// checkBlobs has blobs that are not reported
				// in BatchUpdateBlobsResponse, but not reported
				// as missing by FindMissing, so we can believe
				// them exists in CAS.
				for d := range checkBlobs {
					clog.Warningf(ctx, "recheck missing %s: exists", d)
					uploads[d].done(nil)
				}
			}
		}
	}
	return missingBlobs.get(), nil
}

// blobsToUpload returns a list of blobs to upload by looking up the digest store.
func blobsToUpload(ctx context.Context, blobs []digest.Digest, ds *digest.Store, byteLimit int64) (iter.Seq[*rpb.BatchUpdateBlobsRequest_Request], *missingBlobs) {
	var missings missingBlobs
	ch := make(chan *rpb.BatchUpdateBlobsRequest_Request)

	go func() {
		defer close(ch)
		// allocate for at most 2 BatchUpdateBlobsRequest messages.
		sema := xsemaphore.NewWeighted(byteLimit * 2)
		var wg sync.WaitGroup
		for _, blob := range blobs {
			err := sema.Acquire(ctx, blob.SizeBytes)
			if err != nil {
				missings.append(missingBlob{
					Digest: blob,
					Err:    err,
				})
				clog.Warningf(ctx, "failed to acquire %d: %v", blob.SizeBytes, err)
				continue
			}
			wg.Go(func() {
				defer sema.Release(blob.SizeBytes)
				data, ok := ds.Get(blob)
				if !ok {
					missings.append(missingBlob{
						Digest: blob,
						Err:    errBlobNotInReq,
					})
					clog.Warningf(ctx, "missing %s to upload: %v", blob, errBlobNotInReq)
					return
				}
				var b []byte
				err := FileSemaphore.Do(ctx, func(ctx context.Context) error {
					var err error
					b, err = digest.DataToBytes(ctx, data)
					return err
				})
				if err != nil {
					missings.append(missingBlob{
						Digest: blob,
						Err:    err,
					})
					clog.Warningf(ctx, "read %s to upload: %v", blob, err)
					return
				}
				ch <- &rpb.BatchUpdateBlobsRequest_Request{
					Digest: data.Digest().Proto(),
					Data:   b,
				}
			})
		}
		wg.Wait()
	}()
	return func(yield func(*rpb.BatchUpdateBlobsRequest_Request) bool) {
		for req := range ch {
			if !yield(req) {
				return
			}
		}
	}, &missings
}

// createBatchUpdateBlobsRequests bundles blobs into multiple batch requests.
func createBatchUpdateBlobsRequests(instance string, blobReqs iter.Seq[*rpb.BatchUpdateBlobsRequest_Request], byteLimit int64, numLimit int) iter.Seq[*rpb.BatchUpdateBlobsRequest] {
	return func(yield func(*rpb.BatchUpdateBlobsRequest) bool) {
		// Initial batch request size without blobs.
		batchReqNoReqsSize := int64(proto.Size(&rpb.BatchUpdateBlobsRequest{InstanceName: instance}))
		size := batchReqNoReqsSize
		var reqs []*rpb.BatchUpdateBlobsRequest_Request
		for req := range blobReqs {
			reqs = append(reqs, req)
			nextSize := size + int64(proto.Size(&rpb.BatchUpdateBlobsRequest{Requests: reqs[len(reqs)-1:]}))
			switch {
			case byteLimit > 0 && nextSize > byteLimit:
				// When the batch request exceeds the size limit, it starts creating a new batch request.
				if !yield(&rpb.BatchUpdateBlobsRequest{
					InstanceName: instance,
					Requests:     reqs[:len(reqs)-1],
				}) {
					return
				}
				size = batchReqNoReqsSize + nextSize - size
				reqs = []*rpb.BatchUpdateBlobsRequest_Request{req}

			case len(reqs) == numLimit:
				// When the batch request exceeds the number of blobs. it start creating a new batch request.
				if !yield(&rpb.BatchUpdateBlobsRequest{
					InstanceName: instance,
					Requests:     reqs,
				}) {
					return
				}
				size = batchReqNoReqsSize
				reqs = nil
			default:
				size = nextSize
			}
		}
		if len(reqs) > 0 {
			yield(&rpb.BatchUpdateBlobsRequest{
				InstanceName: instance,
				Requests:     reqs,
			})
		}
	}
}

func (c *Client) uploadWithByteStream(ctx context.Context, digests []digest.Digest, uploads map[digest.Digest]*uploadOp, ds *digest.Store) []missingBlob {
	clog.Infof(ctx, "upload by streaming %d", len(digests))

	var missingBlobs []missingBlob
	bsClient := bpb.NewByteStreamClient(c.casConn)
	for _, d := range digests {
		started := time.Now()
		data, ok := ds.Get(d)
		if !ok {
			clog.Warningf(ctx, "Not found %s in store", d)
			missingBlobs = append(missingBlobs, missingBlob{
				Digest: d,
				Err:    errBlobNotInReq,
			})
			continue
		}
		err := retry.Do(ctx, func() error {
			ctx, cancel := digest.ContextWithTimeout(ctx, d)
			defer cancel()
			rd, err := data.Open(ctx)
			if err != nil {
				return err
			}
			defer rd.Close()
			resourceName := c.uploadResourceName(d)
			if log.V(1) {
				clog.Infof(ctx, "put %s", resourceName)
			}
			wr, err := bytestreamio.Create(ctx, bsClient, c.uploadResourceName(d), data.String())
			if err != nil {
				return err
			}
			cwr, err := c.newEncoder(wr, d)
			if err != nil {
				wr.Close()
				return err
			}
			_, err = io.Copy(cwr, rd)
			if err != nil {
				cwr.Close()
				wr.Close()
				return err
			}
			err = cwr.Close()
			if err != nil {
				wr.Close()
				return err
			}
			err = wr.Close()
			if err != nil {
				// Some REAPI backends may return non-standard
				// committed size, or error in CloseAndRecv.
				// Check it by FindMissingBlobs API to see if
				// the blob is already uploaded or not.
				ds, merr := c.Missing(ctx, []digest.Digest{d})
				if merr == nil && len(ds) == 0 {
					clog.Infof(ctx, "bytestreamio.Create: %v -> %v exists in CAS", err, d)
					err = nil
				} else {
					clog.Warningf(ctx, "bytestreamio.Create: %v -> missing %v, %v", err, ds, merr)
					err = status.Errorf(codes.Internal, "%v", err)
				}
			}
			return err
		})
		c.m.WriteDone(int(d.SizeBytes), err)
		uploads[d].done(err)
		if err != nil {
			clog.Warningf(ctx, "Failed to stream %s in %s: %v", data, time.Since(started), err)
			missingBlobs = append(missingBlobs, missingBlob{
				Digest: d,
				Err:    err,
			})
			continue
		}
		clog.Infof(ctx, "uploaded streaming %s in %s err=%v", data, time.Since(started), err)
	}
	clog.Infof(ctx, "uploaded by streaming %d blobs (missing:%d)", len(digests), len(missingBlobs))

	return missingBlobs
}

// resourceName constructs a resource name for uploading the blob identified by the digest.
// For uncompressed blob. the format is
//
// `{instance_name}/uploads/{uuid}/blobs/{hash}/{size}`
//
// # For compressed blob, the format is
//
// `{instance_name}/uploads/{uuid}/compressed-blobs/{compressor}/{uncompressed_hash}/{uncompressed_size}`
//
// See also the API document.
// https://github.com/bazelbuild/remote-apis/blob/64cc5e9e422c93e1d7f0545a146fd84fcc0e8b47/build/bazel/remote/execution/v2/remote_execution.proto#L211-L239
func (c *Client) uploadResourceName(d digest.Digest) string {
	if c.useCompressedBlob(d) {
		return path.Join(c.opt.Instance, "uploads", uuid.New().String(),
			"compressed-blobs",
			strings.ToLower(c.getCompressor().String()),
			d.Hash,
			strconv.FormatInt(d.SizeBytes, 10))
	}
	return path.Join(c.opt.Instance, "uploads", uuid.New().String(), "blobs", d.Hash, strconv.FormatInt(d.SizeBytes, 10))
}

// FileURI returns bytestream URI for digest.
func (c *Client) FileURI(d digest.Digest) string {
	// compressed-blobs is not supported?
	return fmt.Sprintf("bytestream://%s/%s", c.opt.Address, path.Join(c.opt.Instance, "blobs", d.Hash, strconv.FormatInt(d.SizeBytes, 10)))
}

// newEncoder returns an encoder to compress blob.
// For uncompressed blob, it returns a nop closer.
func (c *Client) newEncoder(w io.Writer, d digest.Digest) (io.WriteCloser, error) {
	if c.useCompressedBlob(d) {
		switch comp := c.getCompressor(); comp {
		case rpb.Compressor_ZSTD:
			return zstd.NewWriter(w)
		case rpb.Compressor_DEFLATE:
			return flate.NewWriter(w, flate.DefaultCompression)
		default:
			return nil, fmt.Errorf("unsupported compressor %q", comp)
		}
	}
	return nopWriteCloser{w}, nil
}

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error { return nil }
