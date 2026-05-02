// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/server"
)

// dialBufconn dials the in-memory bufconn listener and returns the
// resulting client conn. Used for tests that want to share an explicitly
// constructed CAS with the server (so they can inspect tmpDir).
func dialBufconn(t *testing.T, lis *bufconn.Listener) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough://bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial bufnet: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// uploadInChunks streams data into a Write stream from offset 0 up to but
// not including stopAt, sending FinishWrite=false on every chunk. It does
// not close the stream — the caller decides whether to finish or break it.
func uploadInChunks(t *testing.T, stream bspb.ByteStream_WriteClient, resName string, data []byte, chunkSize int, stopAt int) {
	t.Helper()
	offset := 0
	for offset < stopAt {
		end := min(offset+chunkSize, stopAt)
		if err := stream.Send(&bspb.WriteRequest{
			ResourceName: resName,
			WriteOffset:  int64(offset),
			Data:         data[offset:end],
			FinishWrite:  false,
		}); err != nil {
			t.Fatalf("send chunk at %d: %v", offset, err)
		}
		offset = end
	}
}

// breakStream simulates a network break: closes the client send side
// without finish_write, then drains the server's response. The server
// must see the stream end mid-upload, keep the staging file, and report
// Canceled. Unlike a context.Cancel, this is fully deterministic — the
// CloseAndRecv handshake ensures every byte the client Send'd has been
// processed by the server before we return.
func breakStream(t *testing.T, stream bspb.ByteStream_WriteClient) {
	t.Helper()
	_, err := stream.CloseAndRecv()
	if err == nil {
		t.Fatal("CloseAndRecv succeeded on a stream that was supposed to break")
	}
	if got := status.Code(err); got != codes.Canceled {
		t.Fatalf("stream-break status = %s, want Canceled (err=%v)", got, err)
	}
}

// readBlob reads a blob via ByteStream.Read and returns the bytes.
func readBlob(t *testing.T, ctx context.Context, client bspb.ByteStreamClient, d *struct {
	Hash string
	Size int64
}) []byte {
	t.Helper()
	rs, err := client.Read(ctx, &bspb.ReadRequest{
		ResourceName: fmt.Sprintf("test/blobs/%s/%d", d.Hash, d.Size),
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	var buf bytes.Buffer
	for {
		chunk, err := rs.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Recv: %v", err)
		}
		buf.Write(chunk.Data)
	}
	return buf.Bytes()
}

// TestWriteResumeIdentity verifies the identity-upload happy path: the
// client uploads the first half of a blob, the stream is cancelled
// before finish_write, and a fresh stream resumes at the committed
// offset and finishes. The reassembled blob must round-trip via Read.
func TestWriteResumeIdentity(t *testing.T) {
	ctx := t.Context()
	client, _ := setupTest(ctx, t, server.Config{})

	const blobSize = 4 * 1024 * 1024
	blobData := make([]byte, blobSize)
	if _, err := rand.Read(blobData); err != nil {
		t.Fatalf("rand: %v", err)
	}
	d := digest.FromBlob(blobData).ToProto()
	uploadID := uuid.New()
	resName := fmt.Sprintf("test/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.SizeBytes)

	// First stream: upload exactly half, then break the stream.
	stream, err := client.Write(ctx)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	half := blobSize / 2
	uploadInChunks(t, stream, resName, blobData, 512*1024, half)
	breakStream(t, stream)

	// QueryWriteStatus must report exactly half — every byte we Send'd
	// has been processed by the server (CloseAndRecv was synchronous),
	// so this is a strict equality assertion, not a polling one.
	resp, err := client.QueryWriteStatus(ctx, &bspb.QueryWriteStatusRequest{ResourceName: resName})
	if err != nil {
		t.Fatalf("QueryWriteStatus: %v", err)
	}
	if resp.CommittedSize != int64(half) {
		t.Fatalf("CommittedSize after break = %d, want %d", resp.CommittedSize, half)
	}

	// Second stream: resume at committed_size and finish.
	stream2, err := client.Write(ctx)
	if err != nil {
		t.Fatalf("Write (resume): %v", err)
	}
	offset := half
	chunkSize := 512 * 1024
	for offset < blobSize {
		end := min(offset+chunkSize, blobSize)
		if err := stream2.Send(&bspb.WriteRequest{
			ResourceName: resName,
			WriteOffset:  int64(offset),
			Data:         blobData[offset:end],
			FinishWrite:  end == blobSize,
		}); err != nil {
			t.Fatalf("send resumed chunk at %d: %v", offset, err)
		}
		offset = end
	}
	resp2, err := stream2.CloseAndRecv()
	if err != nil {
		t.Fatalf("CloseAndRecv: %v", err)
	}
	if resp2.CommittedSize != d.SizeBytes {
		t.Errorf("CommittedSize = %d, want %d", resp2.CommittedSize, d.SizeBytes)
	}

	// Round-trip the blob to verify the bytes are intact.
	got := readBlob(t, ctx, client, &struct {
		Hash string
		Size int64
	}{d.Hash, d.SizeBytes})
	if !bytes.Equal(got, blobData) {
		t.Error("read-back blob differs from original")
	}
}

// TestWriteResumeIdentity_QueryWriteStatusReturnsCommittedSize verifies
// that QueryWriteStatus returns the bytes the server actually accepted.
func TestWriteResumeIdentity_QueryWriteStatusReturnsCommittedSize(t *testing.T) {
	ctx := t.Context()
	client, _ := setupTest(ctx, t, server.Config{})

	const blobSize = 1 * 1024 * 1024
	blobData := make([]byte, blobSize)
	_, _ = rand.Read(blobData)
	d := digest.FromBlob(blobData).ToProto()
	uploadID := uuid.New()
	resName := fmt.Sprintf("test/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.SizeBytes)

	// Before any upload: committed_size = 0, complete = false.
	resp, err := client.QueryWriteStatus(ctx, &bspb.QueryWriteStatusRequest{ResourceName: resName})
	if err != nil {
		t.Fatalf("QueryWriteStatus (pre): %v", err)
	}
	if resp.CommittedSize != 0 || resp.Complete {
		t.Errorf("pre-upload status: got %+v, want {0, false}", resp)
	}

	// Stream one chunk, then break.
	stream, _ := client.Write(ctx)
	const sent = 256 * 1024
	if err := stream.Send(&bspb.WriteRequest{
		ResourceName: resName,
		WriteOffset:  0,
		Data:         blobData[:sent],
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	breakStream(t, stream)

	resp, err = client.QueryWriteStatus(ctx, &bspb.QueryWriteStatusRequest{ResourceName: resName})
	if err != nil {
		t.Fatalf("QueryWriteStatus (post): %v", err)
	}
	if resp.CommittedSize != int64(sent) || resp.Complete {
		t.Errorf("post-upload status: got %+v, want {%d, false}", resp, sent)
	}
}

// TestWriteResumeWrongOffset_OutOfRange verifies that a resume with
// write_offset != committed_size returns OUT_OF_RANGE.
func TestWriteResumeWrongOffset_OutOfRange(t *testing.T) {
	ctx := t.Context()
	client, _ := setupTest(ctx, t, server.Config{})

	blobData := make([]byte, 256*1024)
	_, _ = rand.Read(blobData)
	d := digest.FromBlob(blobData).ToProto()
	uploadID := uuid.New()
	resName := fmt.Sprintf("test/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.SizeBytes)

	// First stream: upload 64 KB, break.
	stream, _ := client.Write(ctx)
	const sent = 64 * 1024
	_ = stream.Send(&bspb.WriteRequest{ResourceName: resName, WriteOffset: 0, Data: blobData[:sent]})
	breakStream(t, stream)
	resp, err := client.QueryWriteStatus(ctx, &bspb.QueryWriteStatusRequest{ResourceName: resName})
	if err != nil || resp.CommittedSize != int64(sent) {
		t.Fatalf("partial not registered: resp=%+v err=%v", resp, err)
	}

	// Second stream: claim a wrong offset.
	stream2, _ := client.Write(ctx)
	if err := stream2.Send(&bspb.WriteRequest{
		ResourceName: resName,
		WriteOffset:  int64(sent) + 1, // off-by-one beyond committed
		Data:         blobData[sent : sent+1024],
		FinishWrite:  false,
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	_, err = stream2.CloseAndRecv()
	if err == nil {
		t.Fatal("CloseAndRecv succeeded; want OutOfRange")
	}
	if got := status.Code(err); got != codes.OutOfRange {
		t.Errorf("status code = %s, want OutOfRange (err=%v)", got, err)
	}
}

// TestWriteResumeUnknownUpload_NotFound verifies that resuming a fresh
// uploadID (no partial entry) with write_offset > 0 returns NOT_FOUND.
func TestWriteResumeUnknownUpload_NotFound(t *testing.T) {
	ctx := t.Context()
	client, _ := setupTest(ctx, t, server.Config{})

	blobData := make([]byte, 1024)
	d := digest.FromBlob(blobData).ToProto()
	uploadID := uuid.New() // never used before
	resName := fmt.Sprintf("test/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.SizeBytes)

	stream, _ := client.Write(ctx)
	_ = stream.Send(&bspb.WriteRequest{
		ResourceName: resName,
		WriteOffset:  100,
		Data:         blobData[100:200],
	})
	_, err := stream.CloseAndRecv()
	if err == nil {
		t.Fatal("CloseAndRecv succeeded; want NotFound")
	}
	if got := status.Code(err); got != codes.NotFound {
		t.Errorf("status code = %s, want NotFound (err=%v)", got, err)
	}
}

// TestWriteResumeRestartFromZero verifies that if the client opens a
// fresh stream with write_offset=0 against an existing partial, the
// staging file is truncated and the upload restarts cleanly.
func TestWriteResumeRestartFromZero(t *testing.T) {
	ctx := t.Context()
	client, _ := setupTest(ctx, t, server.Config{})

	blobData := make([]byte, 256*1024)
	_, _ = rand.Read(blobData)
	d := digest.FromBlob(blobData).ToProto()
	uploadID := uuid.New()
	resName := fmt.Sprintf("test/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.SizeBytes)

	// First stream: upload half, break.
	stream, _ := client.Write(ctx)
	half := len(blobData) / 2
	_ = stream.Send(&bspb.WriteRequest{ResourceName: resName, WriteOffset: 0, Data: blobData[:half]})
	breakStream(t, stream)
	resp, err := client.QueryWriteStatus(ctx, &bspb.QueryWriteStatusRequest{ResourceName: resName})
	if err != nil || resp.CommittedSize != int64(half) {
		t.Fatalf("partial not registered: resp=%+v err=%v", resp, err)
	}

	// Second stream: start over from offset 0, send the whole blob.
	stream2, _ := client.Write(ctx)
	_ = stream2.Send(&bspb.WriteRequest{
		ResourceName: resName,
		WriteOffset:  0,
		Data:         blobData,
		FinishWrite:  true,
	})
	resp2, err := stream2.CloseAndRecv()
	if err != nil {
		t.Fatalf("CloseAndRecv: %v", err)
	}
	if resp2.CommittedSize != d.SizeBytes {
		t.Errorf("CommittedSize = %d, want %d", resp2.CommittedSize, d.SizeBytes)
	}

	got := readBlob(t, ctx, client, &struct {
		Hash string
		Size int64
	}{d.Hash, d.SizeBytes})
	if !bytes.Equal(got, blobData) {
		t.Error("blob differs after restart-from-zero")
	}
}

// TestWriteResumeZstd verifies that zstd-compressed uploads can resume
// at a compressed-stream byte offset. The server stores raw on-wire
// (compressed) bytes, defers decompression to finish_write, and
// validates the digest of the decompressed output.
func TestWriteResumeZstd(t *testing.T) {
	ctx := t.Context()
	client, _ := setupTest(ctx, t, server.Config{})

	const decompressedSize = 1 * 1024 * 1024
	blobData := make([]byte, decompressedSize)
	_, _ = rand.Read(blobData)
	d := digest.FromBlob(blobData).ToProto()

	// Compress the whole blob locally so we know the on-wire bytes the
	// server will see across the two streams.
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	t.Cleanup(func() { _ = enc.Close() })
	compressed := enc.EncodeAll(blobData, nil)

	uploadID := uuid.New()
	resName := fmt.Sprintf("test/uploads/%s/compressed-blobs/zstd/%s/%d", uploadID, d.Hash, d.SizeBytes)

	// First stream: upload roughly half of the compressed bytes, break.
	stream, err := client.Write(ctx)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	half := len(compressed) / 2
	uploadInChunks(t, stream, resName, compressed, 64*1024, half)
	breakStream(t, stream)
	resp, err := client.QueryWriteStatus(ctx, &bspb.QueryWriteStatusRequest{ResourceName: resName})
	if err != nil || resp.CommittedSize != int64(half) {
		t.Fatalf("zstd partial not registered at %d: resp=%+v err=%v", half, resp, err)
	}

	// Second stream: resume at the compressed-bytes committed offset
	// and send the rest with finish_write.
	stream2, err := client.Write(ctx)
	if err != nil {
		t.Fatalf("Write (resume): %v", err)
	}
	offset := half
	chunk := 64 * 1024
	for offset < len(compressed) {
		end := min(offset+chunk, len(compressed))
		if err := stream2.Send(&bspb.WriteRequest{
			ResourceName: resName,
			WriteOffset:  int64(offset),
			Data:         compressed[offset:end],
			FinishWrite:  end == len(compressed),
		}); err != nil {
			t.Fatalf("send resumed compressed chunk at %d: %v", offset, err)
		}
		offset = end
	}
	resp2, err := stream2.CloseAndRecv()
	if err != nil {
		t.Fatalf("CloseAndRecv: %v", err)
	}
	// For compressed uploads, REAPI requires the response committed_size
	// to be the *uncompressed* (digest's) size on success.
	if resp2.CommittedSize != d.SizeBytes {
		t.Errorf("CommittedSize = %d, want %d (uncompressed)", resp2.CommittedSize, d.SizeBytes)
	}

	got := readBlob(t, ctx, client, &struct {
		Hash string
		Size int64
	}{d.Hash, d.SizeBytes})
	if !bytes.Equal(got, blobData) {
		t.Error("zstd round-trip differs from original")
	}
}

// TestWriteResumeMismatchedDigest_InvalidArgument verifies that a resume
// stream whose resource-name digest doesn't match the partial's
// recorded digest is rejected with INVALID_ARGUMENT.
func TestWriteResumeMismatchedDigest_InvalidArgument(t *testing.T) {
	ctx := t.Context()
	client, _ := setupTest(ctx, t, server.Config{})

	blobData := make([]byte, 64*1024)
	_, _ = rand.Read(blobData)
	d := digest.FromBlob(blobData).ToProto()
	uploadID := uuid.New()
	resName := fmt.Sprintf("test/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.SizeBytes)

	// First stream: upload some bytes, break.
	stream, _ := client.Write(ctx)
	const sent = 8 * 1024
	_ = stream.Send(&bspb.WriteRequest{ResourceName: resName, WriteOffset: 0, Data: blobData[:sent]})
	breakStream(t, stream)
	resp, err := client.QueryWriteStatus(ctx, &bspb.QueryWriteStatusRequest{ResourceName: resName})
	if err != nil || resp.CommittedSize != int64(sent) {
		t.Fatalf("partial not registered: resp=%+v err=%v", resp, err)
	}

	// Second stream: same uploadID, different (made-up) digest.
	bogusHash := digest.FromBlob([]byte("different blob")).ToProto().Hash
	bogusResName := fmt.Sprintf("test/uploads/%s/blobs/%s/%d", uploadID, bogusHash, d.SizeBytes)
	stream2, _ := client.Write(ctx)
	_ = stream2.Send(&bspb.WriteRequest{
		ResourceName: bogusResName,
		WriteOffset:  int64(sent),
		Data:         blobData[sent : sent+1024],
	})
	_, err = stream2.CloseAndRecv()
	if err == nil {
		t.Fatal("CloseAndRecv succeeded; want InvalidArgument")
	}
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Errorf("status code = %s, want InvalidArgument (err=%v)", got, err)
	}
}

// TestSweeperEvictsIdlePartial verifies that the idle sweeper drops a
// partial entry and removes its staging file once the entry's
// lastTouched is older than partialUploadTTL. Uses an in-process
// Service with a fake clock so the test runs in milliseconds.
func TestSweeperEvictsIdlePartial(t *testing.T) {
	dataDir := t.TempDir()
	cas, err := New(t.Context(), dataDir, false)
	if err != nil {
		t.Fatalf("New CAS: %v", err)
	}

	// Construct a Service in-process so we can drive the clock and
	// invoke sweep() directly without waiting for the ticker.
	svc := newService(t.Context(), cas, server.Config{}, nil, nil)
	defer func() {
		// runSweeper exits when t.Context cancels; nothing to do here.
	}()

	// Inject a fake clock starting at a fixed instant.
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	// Plant a partial entry with a stale lastTouched.
	uploadID := uuid.New()
	stagingPath := svc.cas.stagingPath(uploadID)
	if err := os.WriteFile(stagingPath, []byte("partial bytes"), 0644); err != nil {
		t.Fatalf("write staging: %v", err)
	}
	svc.partialsMu.Lock()
	svc.partials[uploadID] = &partialUpload{
		uploadID:       uploadID,
		expectedDigest: digest.Digest{Hash: "deadbeef", Size: 100},
		committedSize:  13,
		lastTouched:    now.Add(-2 * partialUploadTTL),
	}
	svc.partialsMu.Unlock()

	// Run one sweep at the fake "now". The entry's lastTouched is
	// 2*TTL in the past, so it should be evicted.
	svc.sweep()

	svc.partialsMu.Lock()
	_, stillThere := svc.partials[uploadID]
	svc.partialsMu.Unlock()
	if stillThere {
		t.Error("idle partial was not evicted from the map")
	}
	if _, err := os.Stat(stagingPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("staging file still present at %s (stat err=%v)", stagingPath, err)
	}
}

// TestSweeperKeepsActiveAndRecent verifies that the sweeper does not
// touch (a) entries currently held by an active stream (inUse=true) or
// (b) entries whose lastTouched is within the TTL.
func TestSweeperKeepsActiveAndRecent(t *testing.T) {
	dataDir := t.TempDir()
	cas, err := New(t.Context(), dataDir, false)
	if err != nil {
		t.Fatalf("New CAS: %v", err)
	}
	svc := newService(t.Context(), cas, server.Config{}, nil, nil)
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	// "active": inUse=true, recent. Must survive.
	activeID := uuid.New()
	activePath := svc.cas.stagingPath(activeID)
	if err := os.WriteFile(activePath, []byte("active"), 0644); err != nil {
		t.Fatalf("write active: %v", err)
	}
	activePartial := &partialUpload{
		uploadID:    activeID,
		lastTouched: now.Add(-2 * partialUploadTTL), // would be evicted if inUse weren't set
		inUse:       true,
	}
	// Hold p.mu like an active Write would.
	activePartial.mu.Lock()
	defer activePartial.mu.Unlock()

	// "recent": idle but within TTL. Must survive.
	recentID := uuid.New()
	recentPath := svc.cas.stagingPath(recentID)
	if err := os.WriteFile(recentPath, []byte("recent"), 0644); err != nil {
		t.Fatalf("write recent: %v", err)
	}
	recentPartial := &partialUpload{
		uploadID:    recentID,
		lastTouched: now.Add(-partialUploadTTL / 2),
	}

	svc.partialsMu.Lock()
	svc.partials[activeID] = activePartial
	svc.partials[recentID] = recentPartial
	svc.partialsMu.Unlock()

	svc.sweep()

	svc.partialsMu.Lock()
	_, activeAlive := svc.partials[activeID]
	_, recentAlive := svc.partials[recentID]
	svc.partialsMu.Unlock()
	if !activeAlive {
		t.Error("active partial was incorrectly evicted")
	}
	if !recentAlive {
		t.Error("recent partial was incorrectly evicted")
	}
	for name, p := range map[string]string{"active": activePath, "recent": recentPath} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s staging file missing at %s: %v", name, p, err)
		}
	}
}

// TestStagingFileSurvivesStreamBreak verifies the on-disk invariant
// that lets resume work: when a Write stream ends without finish_write,
// the staging file under {cas.tmpDir}/{uploadID} stays on disk until
// either a successful resume or the sweeper evicts it.
func TestStagingFileSurvivesStreamBreak(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	cas, err := New(ctx, dataDir, false)
	if err != nil {
		t.Fatalf("New CAS: %v", err)
	}
	tmpDir := filepath.Join(dataDir, "tmp")

	// Stand up a server backed by this exact CAS so we can inspect tmpDir.
	lis := startTestServer(t, cas, server.Config{})
	conn := dialBufconn(t, lis)
	client := bspb.NewByteStreamClient(conn)

	blobData := make([]byte, 8*1024)
	_, _ = rand.Read(blobData)
	d := digest.FromBlob(blobData).ToProto()
	uploadID := uuid.New()
	resName := fmt.Sprintf("test/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.SizeBytes)

	stream, _ := client.Write(ctx)
	_ = stream.Send(&bspb.WriteRequest{ResourceName: resName, WriteOffset: 0, Data: blobData[:4096]})
	breakStream(t, stream)

	stagingPath := filepath.Join(tmpDir, uploadID.String())
	fi, err := os.Stat(stagingPath)
	if err != nil {
		t.Fatalf("staging file missing at %s: %v", stagingPath, err)
	}
	if fi.Size() != 4096 {
		t.Errorf("staging file size = %d, want 4096", fi.Size())
	}
}
