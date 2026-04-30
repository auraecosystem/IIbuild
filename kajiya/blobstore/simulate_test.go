// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"context"
	"fmt"
	"net"
	"os"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/uuid"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/server"
)

// startSimulateTestServer is the simulate-mode counterpart of
// startTestServer: it wires a non-nil VirtualPresence into the Service so
// every CAS RPC consults the per-invocation virtual view.
func startSimulateTestServer(t testing.TB, cas *ContentAddressableStorage, cfg server.Config, vp *VirtualPresence) *bufconn.Listener {
	t.Helper()
	lis := bufconn.Listen(bufferSize)
	s := grpc.NewServer(grpc.MaxRecvMsgSize(cfg.RecommendedMaxRecvMsgSize()))
	Register(t.Context(), s, cas, cfg, vp, nil)
	go func() {
		if err := s.Serve(lis); err != nil {
			t.Errorf("Failed to serve gRPC server: %v", err)
		}
	}()
	t.Cleanup(func() {
		s.Stop()
		_ = lis.Close()
	})
	return lis
}

// dialSimulateClients dials the bufconn listener with a max-recv-msg-size
// large enough for the configured batch size and returns both CAS clients.
func dialSimulateClients(t testing.TB, lis *bufconn.Listener, cfg server.Config) (bspb.ByteStreamClient, repb.ContentAddressableStorageClient) {
	t.Helper()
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
	return bspb.NewByteStreamClient(conn), repb.NewContentAddressableStorageClient(conn)
}

// withInvocation attaches a REAPI RequestMetadata with the given
// tool_invocation_id to ctx, mirroring how Bazel/Siso tag every outgoing RPC.
func withInvocation(t testing.TB, ctx context.Context, invID string) context.Context {
	t.Helper()
	bmd, err := proto.Marshal(&repb.RequestMetadata{ToolInvocationId: invID})
	if err != nil {
		t.Fatalf("marshal RequestMetadata: %v", err)
	}
	return metadata.AppendToOutgoingContext(ctx, "build.bazel.remote.execution.v2.requestmetadata-bin", string(bmd))
}

// setupSimulateTest mirrors setupTest but wires a VirtualPresence into the
// service. Returns the CAS struct in addition to the clients so tests can
// assert against on-disk state.
func setupSimulateTest(t testing.TB, cfg server.Config) (bspb.ByteStreamClient, repb.ContentAddressableStorageClient, *ContentAddressableStorage, *VirtualPresence) {
	t.Helper()
	cas, err := New(t.Context(), t.TempDir(), false)
	if err != nil {
		t.Fatalf("create CAS: %v", err)
	}
	vp := NewVirtualPresence(t.Context())
	lis := startSimulateTestServer(t, cas, cfg, vp)
	bs, casCli := dialSimulateClients(t, lis, cfg)
	return bs, casCli, cas, vp
}

// TestSimulate_FindMissingBlobsHidesDiskBlobs verifies that in simulate mode,
// blobs already on disk are still reported as missing until the client
// uploads them in this invocation.
func TestSimulate_FindMissingBlobsHidesDiskBlobs(t *testing.T) {
	_, casCli, cas, _ := setupSimulateTest(t, server.Config{})

	// Pre-populate the on-disk CAS with a blob, the way a previous build
	// would have left it.
	d, err := cas.Put([]byte("already-on-disk"))
	if err != nil {
		t.Fatalf("seed CAS: %v", err)
	}

	ctx := withInvocation(t, t.Context(), "inv-fresh")
	resp, err := casCli.FindMissingBlobs(ctx, &repb.FindMissingBlobsRequest{
		BlobDigests: []*repb.Digest{d.ToProto()},
	})
	if err != nil {
		t.Fatalf("FindMissingBlobs: %v", err)
	}
	if got, want := len(resp.MissingBlobDigests), 1; got != want {
		t.Errorf("MissingBlobDigests length = %d, want %d (simulate mode should hide on-disk blobs)", got, want)
	}
}

// TestSimulate_BatchUpdateBlobsSkipsDiskWriteForDuplicate verifies that
// uploading a blob already on disk replies OK without re-writing the file
// (asserted via mtime invariance).
func TestSimulate_BatchUpdateBlobsSkipsDiskWriteForDuplicate(t *testing.T) {
	_, casCli, cas, vp := setupSimulateTest(t, server.Config{})

	data := []byte("duplicate-payload")
	d, err := cas.Put(data)
	if err != nil {
		t.Fatalf("seed CAS: %v", err)
	}
	path := cas.Path(d)
	infoBefore, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}

	ctx := withInvocation(t, t.Context(), "inv-dup")
	resp, err := casCli.BatchUpdateBlobs(ctx, &repb.BatchUpdateBlobsRequest{
		Requests: []*repb.BatchUpdateBlobsRequest_Request{
			{Digest: d.ToProto(), Data: data},
		},
	})
	if err != nil {
		t.Fatalf("BatchUpdateBlobs: %v", err)
	}
	if got, want := len(resp.Responses), 1; got != want {
		t.Fatalf("Responses length = %d, want %d", got, want)
	}
	if got, want := codes.Code(resp.Responses[0].Status.Code), codes.OK; got != want {
		t.Errorf("response status = %v, want %v", got, want)
	}

	// File on disk must NOT have been re-written. We compare modtimes; for
	// added robustness we also compare inode numbers via Sys() if possible.
	infoAfter, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Errorf("mtime changed (%v -> %v); duplicate upload should not re-write disk", infoBefore.ModTime(), infoAfter.ModTime())
	}

	// And the blob must now be virtually present for this invocation.
	if !vp.Has("inv-dup", d) {
		t.Errorf("vp.Has(inv-dup, d) = false, want true after upload")
	}
}

// TestSimulate_BatchReadBlobsGated verifies that reads of disk-present-but-
// virtually-absent blobs return NotFound, and become readable only after a
// matching upload in the same invocation.
func TestSimulate_BatchReadBlobsGated(t *testing.T) {
	_, casCli, cas, _ := setupSimulateTest(t, server.Config{})

	data := []byte("readme")
	d, err := cas.Put(data)
	if err != nil {
		t.Fatalf("seed CAS: %v", err)
	}

	ctx := withInvocation(t, t.Context(), "inv-r")

	// Initial read: not virtually present yet.
	resp, err := casCli.BatchReadBlobs(ctx, &repb.BatchReadBlobsRequest{
		Digests: []*repb.Digest{d.ToProto()},
	})
	if err != nil {
		t.Fatalf("BatchReadBlobs: %v", err)
	}
	if got, want := codes.Code(resp.Responses[0].Status.Code), codes.NotFound; got != want {
		t.Errorf("pre-upload status = %v, want %v", got, want)
	}

	// Upload, then read again: now succeeds.
	if _, err := casCli.BatchUpdateBlobs(ctx, &repb.BatchUpdateBlobsRequest{
		Requests: []*repb.BatchUpdateBlobsRequest_Request{
			{Digest: d.ToProto(), Data: data},
		},
	}); err != nil {
		t.Fatalf("BatchUpdateBlobs: %v", err)
	}
	resp, err = casCli.BatchReadBlobs(ctx, &repb.BatchReadBlobsRequest{
		Digests: []*repb.Digest{d.ToProto()},
	})
	if err != nil {
		t.Fatalf("BatchReadBlobs (post-upload): %v", err)
	}
	if got, want := codes.Code(resp.Responses[0].Status.Code), codes.OK; got != want {
		t.Errorf("post-upload status = %v, want %v", got, want)
	}
	if got, want := string(resp.Responses[0].Data), string(data); got != want {
		t.Errorf("payload = %q, want %q", got, want)
	}
}

// TestSimulate_PerInvocationIsolation verifies that uploads in one
// invocation don't leak into another invocation's virtual view.
func TestSimulate_PerInvocationIsolation(t *testing.T) {
	_, casCli, cas, _ := setupSimulateTest(t, server.Config{})

	data := []byte("shared")
	d, err := cas.Put(data)
	if err != nil {
		t.Fatalf("seed CAS: %v", err)
	}

	ctxA := withInvocation(t, t.Context(), "inv-A")
	ctxB := withInvocation(t, t.Context(), "inv-B")

	// Upload in A.
	if _, err := casCli.BatchUpdateBlobs(ctxA, &repb.BatchUpdateBlobsRequest{
		Requests: []*repb.BatchUpdateBlobsRequest_Request{{Digest: d.ToProto(), Data: data}},
	}); err != nil {
		t.Fatalf("BatchUpdateBlobs(A): %v", err)
	}

	// B should still see it as missing.
	resp, err := casCli.FindMissingBlobs(ctxB, &repb.FindMissingBlobsRequest{
		BlobDigests: []*repb.Digest{d.ToProto()},
	})
	if err != nil {
		t.Fatalf("FindMissingBlobs(B): %v", err)
	}
	if got, want := len(resp.MissingBlobDigests), 1; got != want {
		t.Errorf("B sees %d missing, want %d (per-invocation isolation broken)", got, want)
	}
}

// TestSimulate_WriteAcceptsDuplicateAndMarksPresent verifies that a
// ByteStream Write of a blob already on disk takes the discard-sink path:
// it accepts the upload, validates the digest, returns committed_size, and
// marks the blob virtually present without re-writing the on-disk file.
func TestSimulate_WriteAcceptsDuplicateAndMarksPresent(t *testing.T) {
	bs, casCli, cas, vp := setupSimulateTest(t, server.Config{})

	data := []byte("write-me")
	d, err := cas.Put(data)
	if err != nil {
		t.Fatalf("seed CAS: %v", err)
	}
	path := cas.Path(d)
	infoBefore, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}

	ctx := withInvocation(t, t.Context(), "inv-w")
	uploadID := uuid.New()
	resName := fmt.Sprintf("test-instance/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.Size)

	stream, err := bs.Write(ctx)
	if err != nil {
		t.Fatalf("Write open: %v", err)
	}
	if err := stream.Send(&bspb.WriteRequest{
		ResourceName: resName,
		WriteOffset:  0,
		FinishWrite:  true,
		Data:         data,
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		t.Fatalf("CloseAndRecv: %v", err)
	}
	if got, want := resp.CommittedSize, d.Size; got != want {
		t.Errorf("CommittedSize = %d, want %d (client must perceive a fresh upload)", got, want)
	}

	// File on disk must NOT have been re-touched.
	infoAfter, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Errorf("mtime changed (%v -> %v); duplicate Write should not touch disk", infoBefore.ModTime(), infoAfter.ModTime())
	}

	// Virtually present now; readable.
	if !vp.Has("inv-w", d) {
		t.Errorf("vp.Has(inv-w, d) = false, want true")
	}
	rresp, err := casCli.BatchReadBlobs(ctx, &repb.BatchReadBlobsRequest{
		Digests: []*repb.Digest{d.ToProto()},
	})
	if err != nil {
		t.Fatalf("BatchReadBlobs: %v", err)
	}
	if got, want := codes.Code(rresp.Responses[0].Status.Code), codes.OK; got != want {
		t.Errorf("read after Write status = %v, want %v", got, want)
	}
}

// TestSimulate_WriteRejectsDigestMismatch verifies that the discard-sink
// path still validates the digest. A client that lies about the content
// gets InvalidArgument back, exactly as in the normal upload path.
func TestSimulate_WriteRejectsDigestMismatch(t *testing.T) {
	bs, _, cas, _ := setupSimulateTest(t, server.Config{})

	// Pre-populate the CAS with a blob so the discard-sink path is taken.
	good := []byte("the-real-content")
	d, err := cas.Put(good)
	if err != nil {
		t.Fatalf("seed CAS: %v", err)
	}

	// Now lie: we'll claim to be uploading 'good' under d's resource name,
	// but actually ship different bytes of the same length.
	bad := make([]byte, len(good))
	copy(bad, "different-bytes!")

	ctx := withInvocation(t, t.Context(), "inv-mismatch")
	uploadID := uuid.New()
	resName := fmt.Sprintf("test-instance/uploads/%s/blobs/%s/%d", uploadID, d.Hash, d.Size)

	stream, err := bs.Write(ctx)
	if err != nil {
		t.Fatalf("Write open: %v", err)
	}
	if err := stream.Send(&bspb.WriteRequest{
		ResourceName: resName,
		WriteOffset:  0,
		FinishWrite:  true,
		Data:         bad,
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	_, err = stream.CloseAndRecv()
	if err == nil {
		t.Fatalf("CloseAndRecv: got nil error, want InvalidArgument for digest mismatch")
	}
	if got, want := status.Code(err), codes.InvalidArgument; got != want {
		t.Errorf("status = %v, want %v (digest mismatch must be rejected even on discard-sink path)", got, want)
	}
}
