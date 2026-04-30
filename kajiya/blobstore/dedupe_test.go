// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/uuid"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/server"
)

// startDedupeTestServer registers a Service with both a DedupChecker and a
// captured slog handler so tests can assert on the error log output.
func startDedupeTestServer(t testing.TB, cas *ContentAddressableStorage, cfg server.Config) (*bufconn.Listener, *DedupChecker, *bytes.Buffer) {
	t.Helper()
	dc := NewDedupChecker(t.Context())

	logBuf := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelError}))
	prev := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(prev) })

	lis := bufconn.Listen(bufferSize)
	s := grpc.NewServer(grpc.MaxRecvMsgSize(cfg.RecommendedMaxRecvMsgSize()))
	Register(t.Context(), s, cas, cfg, nil, dc)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(func() {
		s.Stop()
		_ = lis.Close()
	})
	return lis, dc, logBuf
}

func setupDedupeTest(t testing.TB) (bspb.ByteStreamClient, repb.ContentAddressableStorageClient, *ContentAddressableStorage, *DedupChecker, *bytes.Buffer) {
	t.Helper()
	cas, err := New(t.Context(), t.TempDir(), false)
	if err != nil {
		t.Fatalf("create CAS: %v", err)
	}
	cfg := server.Config{}
	lis, dc, logBuf := startDedupeTestServer(t, cas, cfg)
	conn, err := grpc.NewClient("passthrough://bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(cfg.RecommendedMaxRecvMsgSize())),
	)
	if err != nil {
		t.Fatalf("dial bufnet: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return bspb.NewByteStreamClient(conn), repb.NewContentAddressableStorageClient(conn), cas, dc, logBuf
}

// TestDedupe_FindMissingBlobsRepeatLogs verifies that re-querying the same
// digest in a single invocation triggers an error log.
func TestDedupe_FindMissingBlobsRepeatLogs(t *testing.T) {
	_, casCli, _, _, logBuf := setupDedupeTest(t)

	d := digest.FromBlob([]byte("payload")).ToProto()
	ctx := withInvocation(t, t.Context(), "inv-q")

	// First query: clean.
	if _, err := casCli.FindMissingBlobs(ctx, &repb.FindMissingBlobsRequest{
		BlobDigests: []*repb.Digest{d},
	}); err != nil {
		t.Fatalf("FindMissingBlobs (first): %v", err)
	}
	if got := logBuf.String(); strings.Contains(got, "strict dedupe") {
		t.Errorf("first query produced strict-dedupe log: %s", got)
	}

	// Second query for the same digest: should log.
	if _, err := casCli.FindMissingBlobs(ctx, &repb.FindMissingBlobsRequest{
		BlobDigests: []*repb.Digest{d},
	}); err != nil {
		t.Fatalf("FindMissingBlobs (second): %v", err)
	}
	if got := logBuf.String(); !strings.Contains(got, "FindMissingBlobs queried same blob twice") {
		t.Errorf("expected dedupe error in log, got: %s", got)
	}
}

// TestDedupe_BatchUpdateBlobsRepeatLogs verifies repeat uploads of the same
// digest in one invocation are flagged.
func TestDedupe_BatchUpdateBlobsRepeatLogs(t *testing.T) {
	_, casCli, _, _, logBuf := setupDedupeTest(t)

	data := []byte("upload-me")
	d := digest.FromBlob(data).ToProto()
	ctx := withInvocation(t, t.Context(), "inv-u")

	for i := range 2 {
		if _, err := casCli.BatchUpdateBlobs(ctx, &repb.BatchUpdateBlobsRequest{
			Requests: []*repb.BatchUpdateBlobsRequest_Request{{Digest: d, Data: data}},
		}); err != nil {
			t.Fatalf("BatchUpdateBlobs[%d]: %v", i, err)
		}
	}
	if got := logBuf.String(); !strings.Contains(got, "BatchUpdateBlobs uploaded same blob twice") {
		t.Errorf("expected dedupe error in log, got: %s", got)
	}
}

// TestDedupe_ByteStreamWriteRepeatLogs verifies that re-uploading the same
// digest via ByteStream Write within one invocation is flagged.
func TestDedupe_ByteStreamWriteRepeatLogs(t *testing.T) {
	bs, _, _, _, logBuf := setupDedupeTest(t)

	data := []byte("stream-me")
	d := digest.FromBlob(data)
	ctx := withInvocation(t, t.Context(), "inv-bs")

	for i := range 2 {
		uploadID := uuid.New()
		resName := fmt.Sprintf("test-instance/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.Size)
		stream, err := bs.Write(ctx)
		if err != nil {
			t.Fatalf("Write open[%d]: %v", i, err)
		}
		if err := stream.Send(&bspb.WriteRequest{
			ResourceName: resName,
			WriteOffset:  0,
			FinishWrite:  true,
			Data:         data,
		}); err != nil {
			t.Fatalf("Send[%d]: %v", i, err)
		}
		if _, err := stream.CloseAndRecv(); err != nil {
			t.Fatalf("CloseAndRecv[%d]: %v", i, err)
		}
	}
	if got := logBuf.String(); !strings.Contains(got, "ByteStream Write uploaded same blob twice") {
		t.Errorf("expected dedupe error in log, got: %s", got)
	}
}

// TestDedupe_PerInvocationIsolation verifies the same blob in two different
// invocations is not flagged.
func TestDedupe_PerInvocationIsolation(t *testing.T) {
	_, casCli, _, _, logBuf := setupDedupeTest(t)

	data := []byte("isolate-me")
	d := digest.FromBlob(data).ToProto()
	ctxA := withInvocation(t, t.Context(), "inv-A")
	ctxB := withInvocation(t, t.Context(), "inv-B")

	if _, err := casCli.BatchUpdateBlobs(ctxA, &repb.BatchUpdateBlobsRequest{
		Requests: []*repb.BatchUpdateBlobsRequest_Request{{Digest: d, Data: data}},
	}); err != nil {
		t.Fatalf("BatchUpdateBlobs(A): %v", err)
	}
	if _, err := casCli.BatchUpdateBlobs(ctxB, &repb.BatchUpdateBlobsRequest{
		Requests: []*repb.BatchUpdateBlobsRequest_Request{{Digest: d, Data: data}},
	}); err != nil {
		t.Fatalf("BatchUpdateBlobs(B): %v", err)
	}
	if got := logBuf.String(); strings.Contains(got, "uploaded same blob twice") {
		t.Errorf("inter-invocation upload should not be flagged, got: %s", got)
	}
}
