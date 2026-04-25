// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec_test

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	errdetailpb "google.golang.org/genproto/googleapis/rpc/errdetails"
	rpcstatuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
	"go.chromium.org/build/kajiya/execution/upstreamexec"
)

// fakeUpstream implements the REAPI server-side surface upstreamexec talks
// to. Tests use it to count and gate RPCs without spinning up a real worker.
//
// The fake's CAS is just an in-memory map keyed by digest. Capabilities
// returns minimal defaults; ByteStream is implemented but unused by these
// tests because the synthetic blobs all fit in BatchUpdateBlobs / BatchReadBlobs.
type fakeUpstream struct {
	repb.UnimplementedCapabilitiesServer
	repb.UnimplementedContentAddressableStorageServer
	repb.UnimplementedExecutionServer
	bspb.UnimplementedByteStreamServer

	mu    sync.Mutex
	blobs map[digest.Digest][]byte

	findMissingCalls atomic.Int64
	batchUpdateCalls atomic.Int64
	batchReadCalls   atomic.Int64
	executeCalls     atomic.Int64

	// Optional gate on BatchUpdateBlobs. When entered is non-nil, the call
	// closes it once on first entry and then blocks on `gate` until tests
	// release it. Lets tests deterministically interleave two Execute calls.
	batchUpdateEntered chan struct{}
	batchUpdateGate    chan struct{}
	enteredOnce        sync.Once

	// outputDigest references the OutputFile blob the synthetic action
	// produces. Stored in fake.blobs at construction time.
	outputDigest *repb.Digest

	// missOnNextExecute, if non-empty, makes the next Execute return
	// FAILED_PRECONDITION/MISSING with these blobs and resets to nil.
	// Protected by mu.
	missOnNextExecute []digest.Digest

	// lastExecuteSkipCacheLookup records the SkipCacheLookup value of the
	// most recent ExecuteRequest. Protected by mu.
	lastExecuteSkipCacheLookup bool

	// resultOverride, if non-nil, replaces the synthesized ActionResult
	// returned by Execute. Lets tests exercise unusual result shapes
	// (e.g. OutputDirectories with only RootDirectoryDigest).
	resultOverride *repb.ActionResult
}

func newFakeUpstream(t *testing.T, outputBytes []byte) *fakeUpstream {
	t.Helper()
	od := digest.FromBlob(outputBytes)
	f := &fakeUpstream{
		blobs:        map[digest.Digest][]byte{od: outputBytes},
		outputDigest: od.ToProto(),
	}
	return f
}

func (f *fakeUpstream) GetCapabilities(ctx context.Context, _ *repb.GetCapabilitiesRequest) (*repb.ServerCapabilities, error) {
	return &repb.ServerCapabilities{
		CacheCapabilities: &repb.CacheCapabilities{
			MaxBatchTotalSizeBytes: 4 * 1024 * 1024,
		},
	}, nil
}

func (f *fakeUpstream) FindMissingBlobs(ctx context.Context, req *repb.FindMissingBlobsRequest) (*repb.FindMissingBlobsResponse, error) {
	f.findMissingCalls.Add(1)
	resp := &repb.FindMissingBlobsResponse{}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, pd := range req.BlobDigests {
		d, err := digest.NewFromProto(pd)
		if err != nil {
			return nil, err
		}
		if _, ok := f.blobs[d]; !ok {
			resp.MissingBlobDigests = append(resp.MissingBlobDigests, pd)
		}
	}
	return resp, nil
}

func (f *fakeUpstream) BatchUpdateBlobs(ctx context.Context, req *repb.BatchUpdateBlobsRequest) (*repb.BatchUpdateBlobsResponse, error) {
	f.batchUpdateCalls.Add(1)
	if f.batchUpdateEntered != nil {
		f.enteredOnce.Do(func() { close(f.batchUpdateEntered) })
		<-f.batchUpdateGate
	}
	resp := &repb.BatchUpdateBlobsResponse{
		Responses: make([]*repb.BatchUpdateBlobsResponse_Response, 0, len(req.Requests)),
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range req.Requests {
		d, err := digest.NewFromProto(r.Digest)
		if err != nil {
			return nil, err
		}
		f.blobs[d] = r.Data
		resp.Responses = append(resp.Responses, &repb.BatchUpdateBlobsResponse_Response{
			Digest: r.Digest,
			Status: &rpcstatuspb.Status{Code: int32(codes.OK)},
		})
	}
	return resp, nil
}

func (f *fakeUpstream) BatchReadBlobs(ctx context.Context, req *repb.BatchReadBlobsRequest) (*repb.BatchReadBlobsResponse, error) {
	f.batchReadCalls.Add(1)
	resp := &repb.BatchReadBlobsResponse{
		Responses: make([]*repb.BatchReadBlobsResponse_Response, 0, len(req.Digests)),
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, pd := range req.Digests {
		d, err := digest.NewFromProto(pd)
		if err != nil {
			return nil, err
		}
		data, ok := f.blobs[d]
		entry := &repb.BatchReadBlobsResponse_Response{Digest: pd}
		if !ok {
			entry.Status = &rpcstatuspb.Status{Code: int32(codes.NotFound)}
		} else {
			entry.Data = data
			entry.Status = &rpcstatuspb.Status{Code: int32(codes.OK)}
		}
		resp.Responses = append(resp.Responses, entry)
	}
	return resp, nil
}

func (f *fakeUpstream) Execute(req *repb.ExecuteRequest, stream repb.Execution_ExecuteServer) error {
	f.executeCalls.Add(1)

	f.mu.Lock()
	f.lastExecuteSkipCacheLookup = req.SkipCacheLookup
	miss := f.missOnNextExecute
	f.missOnNextExecute = nil
	override := f.resultOverride
	f.mu.Unlock()

	var execResp *repb.ExecuteResponse
	if len(miss) > 0 {
		violations := make([]*errdetailpb.PreconditionFailure_Violation, 0, len(miss))
		for _, d := range miss {
			violations = append(violations, &errdetailpb.PreconditionFailure_Violation{
				Type:        "MISSING",
				Subject:     fmt.Sprintf("blobs/%s/%d", d.Hash, d.Size),
				Description: "evicted by fake upstream",
			})
		}
		pfAny, err := anypb.New(&errdetailpb.PreconditionFailure{Violations: violations})
		if err != nil {
			return err
		}
		execResp = &repb.ExecuteResponse{
			Status: &rpcstatuspb.Status{
				Code:    int32(codes.FailedPrecondition),
				Message: "missing blobs",
				Details: []*anypb.Any{pfAny},
			},
		}
	} else {
		ar := override
		if ar == nil {
			ar = &repb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*repb.OutputFile{
					{Path: "out/result.txt", Digest: f.outputDigest},
				},
			}
		}
		execResp = &repb.ExecuteResponse{
			Result: ar,
			Status: &rpcstatuspb.Status{Code: int32(codes.OK)},
		}
	}

	// REAPI's Execute is a server-streaming RPC over a long-running
	// Operation. We don't simulate progress updates — go straight to Done.
	respAny, err := anypb.New(execResp)
	if err != nil {
		return err
	}
	return stream.Send(&longrunningpb.Operation{
		Name: "fake-upstream/op",
		Done: true,
		Result: &longrunningpb.Operation_Response{Response: respAny},
	})
}

// startProxy boots the fake upstream over bufconn, builds an Executor
// pointed at it backed by a fresh local CAS, and returns both.
func startProxy(t *testing.T, fake *fakeUpstream) (*upstreamexec.Executor, *blobstore.ContentAddressableStorage) {
	t.Helper()
	ctx := context.Background()

	srv := grpc.NewServer(grpc.MaxRecvMsgSize(bufSize))
	repb.RegisterCapabilitiesServer(srv, fake)
	repb.RegisterContentAddressableStorageServer(srv, fake)
	repb.RegisterExecutionServer(srv, fake)
	bspb.RegisterByteStreamServer(srv, fake)

	lis := bufconn.Listen(bufSize)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })

	conn, err := grpc.NewClient("passthrough://fake",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial fake upstream: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	cas, err := blobstore.New(ctx, filepath.Join(t.TempDir(), "cas"), true)
	if err != nil {
		t.Fatalf("create local CAS: %v", err)
	}
	executor, err := upstreamexec.New(ctx, conn, cas, "")
	if err != nil {
		t.Fatalf("create executor: %v", err)
	}
	return executor, cas
}

// loadHelloAction stages the same Action protos as putHelloAction (executor_test.go)
// and returns a model.Action ready to feed to executor.Execute.
func loadHelloAction(t *testing.T, cas *blobstore.ContentAddressableStorage) *model.Action {
	t.Helper()
	ad := putHelloAction(t, cas)
	a, err := model.LoadAction(ad, cas)
	if err != nil {
		t.Fatalf("load action: %v", err)
	}
	return a
}

// inputDigests returns the set of digests an Execute call will care about for
// the given Action. Mirrors what upstreamexec.collectInputDigests would
// produce: action + command + every directory blob in the input tree. We
// rebuild it here rather than expose the internal helper, just to inform
// assertions on counter deltas.
func inputDigestsFor(t *testing.T, a *model.Action, cas *blobstore.ContentAddressableStorage) []digest.Digest {
	t.Helper()
	seen := map[digest.Digest]struct{}{}
	out := []digest.Digest{}
	add := func(d digest.Digest) {
		if d == digest.Empty {
			return
		}
		if _, ok := seen[d]; ok {
			return
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	add(a.ActionDigest)
	add(a.CommandDigest)
	it := a.InputTrie.Root().Iterator()
	for {
		_, kd, ok := it.Next()
		if !ok {
			break
		}
		add(kd.Digest)
		for _, f := range kd.Files {
			add(f.Digest)
		}
	}
	return out
}

// TestUpstreamExec_KnownPresentCache verifies that the second Execute for the
// same Action does not call FindMissingBlobs or BatchUpdateBlobs upstream:
// the presence cache populated by the first call covers every input.
func TestUpstreamExec_KnownPresentCache(t *testing.T) {
	fake := newFakeUpstream(t, []byte("hello\n"))
	executor, casA := startProxy(t, fake)

	action := loadHelloAction(t, casA)

	if _, err := executor.Execute(action, model.ExecuteOptions{}); err != nil {
		t.Fatalf("first Execute: %v", err)
	}
	fm1 := fake.findMissingCalls.Load()
	bu1 := fake.batchUpdateCalls.Load()
	if fm1 == 0 {
		t.Fatalf("first Execute did not call FindMissingBlobs")
	}
	if bu1 == 0 {
		t.Fatalf("first Execute did not call BatchUpdateBlobs")
	}

	if _, err := executor.Execute(action, model.ExecuteOptions{}); err != nil {
		t.Fatalf("second Execute: %v", err)
	}
	if got := fake.findMissingCalls.Load(); got != fm1 {
		t.Errorf("second Execute called FindMissingBlobs again: count went %d -> %d (want unchanged)", fm1, got)
	}
	if got := fake.batchUpdateCalls.Load(); got != bu1 {
		t.Errorf("second Execute called BatchUpdateBlobs again: count went %d -> %d (want unchanged)", bu1, got)
	}
	if got, want := fake.executeCalls.Load(), int64(2); got != want {
		t.Errorf("Execute call count = %d, want %d", got, want)
	}
}

// TestUpstreamExec_DedupInFlight verifies that two concurrent Execute calls
// over the same Action dedup their FindMissingBlobs and BatchUpdateBlobs:
// only one goroutine actually issues those upstream RPCs while the other
// waits on the in-flight uploadOp.
func TestUpstreamExec_DedupInFlight(t *testing.T) {
	fake := newFakeUpstream(t, []byte("hello\n"))
	fake.batchUpdateEntered = make(chan struct{})
	fake.batchUpdateGate = make(chan struct{})

	executor, casA := startProxy(t, fake)
	action := loadHelloAction(t, casA)

	type result struct {
		ar  *repb.ActionResult
		err error
	}
	chA := make(chan result, 1)
	chB := make(chan result, 1)

	go func() {
		ar, err := executor.Execute(action, model.ExecuteOptions{})
		chA <- result{ar, err}
	}()

	// Wait until A has reached BatchUpdateBlobs. By then A has already
	// claimed every input digest via knownPresent.LoadOrStore and the
	// uploadOps for those digests are visible to anyone else who looks.
	select {
	case <-fake.batchUpdateEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for first Execute to reach BatchUpdateBlobs")
	}

	// Now start B. We sleep briefly after starting B to give it time to
	// finish claimDigests (where it observes A's *uploadOps and records
	// them as pending) before we release A's gate. claimDigests is a
	// handful of in-memory map ops, so 50 ms is conservative.
	go func() {
		ar, err := executor.Execute(action, model.ExecuteOptions{})
		chB <- result{ar, err}
	}()
	time.Sleep(50 * time.Millisecond)

	close(fake.batchUpdateGate)

	rA := <-chA
	if rA.err != nil {
		t.Fatalf("Execute A: %v", rA.err)
	}
	rB := <-chB
	if rB.err != nil {
		t.Fatalf("Execute B: %v", rB.err)
	}

	if got := fake.findMissingCalls.Load(); got != 1 {
		t.Errorf("FindMissingBlobs called %d times, want 1 (B should have observed A's in-flight uploadOps and waited)", got)
	}
	if got := fake.batchUpdateCalls.Load(); got != 1 {
		t.Errorf("BatchUpdateBlobs called %d times, want 1 (B should not have re-uploaded)", got)
	}
	if got, want := fake.executeCalls.Load(), int64(2); got != want {
		t.Errorf("Execute call count = %d, want %d (each goroutine still issues its own Execute RPC)", got, want)
	}
	// Both goroutines should have received the same OutputFile digest.
	if !proto.Equal(rA.ar.OutputFiles[0].Digest, rB.ar.OutputFiles[0].Digest) {
		t.Errorf("output digests differ: A=%v B=%v", rA.ar.OutputFiles[0].Digest, rB.ar.OutputFiles[0].Digest)
	}
}

// TestUpstreamExec_RecoverEvictedBlob verifies the recovery path: when the
// upstream returns FAILED_PRECONDITION/MISSING for a blob whose presence
// the cache had memoized (simulating RBE TTL eviction), Execute invalidates
// the cache, re-uploads from the local CAS, and retries Execute once.
func TestUpstreamExec_RecoverEvictedBlob(t *testing.T) {
	fake := newFakeUpstream(t, []byte("hello\n"))
	executor, casA := startProxy(t, fake)
	action := loadHelloAction(t, casA)

	// First Execute primes the presence cache for every input digest.
	if _, err := executor.Execute(action, model.ExecuteOptions{}); err != nil {
		t.Fatalf("first Execute: %v", err)
	}

	fmAfterFirst := fake.findMissingCalls.Load()
	buAfterFirst := fake.batchUpdateCalls.Load()
	exAfterFirst := fake.executeCalls.Load()

	// Pick one input digest to "evict" upstream and arm the fake to fail
	// the next Execute for it. Use the command digest — any input works.
	inputs := inputDigestsFor(t, action, casA)
	if len(inputs) < 2 {
		t.Fatalf("expected at least 2 input digests, got %d", len(inputs))
	}
	evicted := action.CommandDigest
	fake.mu.Lock()
	delete(fake.blobs, evicted)
	fake.missOnNextExecute = []digest.Digest{evicted}
	fake.mu.Unlock()

	// Second Execute: phase 1 sees cache hits and skips FindMissing/upload.
	// executeAndWait fails MISSING(evicted). Recovery invalidates the cache
	// entry, re-uploads evicted from the local CAS, retries executeAndWait
	// (which now succeeds because fake.missOnNextExecute is reset).
	if _, err := executor.Execute(action, model.ExecuteOptions{}); err != nil {
		t.Fatalf("second Execute (with eviction recovery): %v", err)
	}

	if got, want := fake.findMissingCalls.Load(), fmAfterFirst; got != want {
		t.Errorf("FindMissingBlobs count = %d, want %d (recovery path skips FMB)", got, want)
	}
	if got, want := fake.batchUpdateCalls.Load(), buAfterFirst+1; got != want {
		t.Errorf("BatchUpdateBlobs count = %d, want %d (one re-upload for the evicted blob)", got, want)
	}
	if got, want := fake.executeCalls.Load(), exAfterFirst+2; got != want {
		t.Errorf("Execute count = %d, want %d (failed attempt + retry inside the second Execute)", got, want)
	}
}

// TestUpstreamExec_ForwardSkipCacheLookup verifies that ExecuteOptions's
// SkipCacheLookup is threaded into the upstream ExecuteRequest. Otherwise
// a caller asking us to bypass the cache (e.g. to reproduce a poisoned
// result) would still get a stale upstream cache hit.
func TestUpstreamExec_ForwardSkipCacheLookup(t *testing.T) {
	fake := newFakeUpstream(t, []byte("hello\n"))
	executor, casA := startProxy(t, fake)
	action := loadHelloAction(t, casA)

	// Default ExecuteOptions: SkipCacheLookup=false should reach the upstream.
	if _, err := executor.Execute(action, model.ExecuteOptions{}); err != nil {
		t.Fatalf("first Execute: %v", err)
	}
	fake.mu.Lock()
	got := fake.lastExecuteSkipCacheLookup
	fake.mu.Unlock()
	if got {
		t.Errorf("first Execute: upstream saw SkipCacheLookup=%v, want false", got)
	}

	// SkipCacheLookup=true must reach the upstream.
	if _, err := executor.Execute(action, model.ExecuteOptions{SkipCacheLookup: true}); err != nil {
		t.Fatalf("second Execute: %v", err)
	}
	fake.mu.Lock()
	got = fake.lastExecuteSkipCacheLookup
	fake.mu.Unlock()
	if !got {
		t.Errorf("second Execute: upstream saw SkipCacheLookup=%v, want true", got)
	}
}

// TestUpstreamExec_RootOnlyOutputDirectory verifies that when the upstream
// returns an OutputDirectory with only RootDirectoryDigest set (and no
// TreeDigest), the proxy still pulls the root + nested directories + every
// referenced file into the local CAS, and populates TreeDigest on the
// result so REAPI clients reading the cached entry can use either form.
func TestUpstreamExec_RootOnlyOutputDirectory(t *testing.T) {
	fake := newFakeUpstream(t, []byte("hello\n"))
	executor, casA := startProxy(t, fake)
	action := loadHelloAction(t, casA)

	// Build a small directory tree in the fake's CAS:
	//   root/
	//     leaf.txt   (content "leaf")
	leafBytes := []byte("leaf")
	leafDigest := digest.FromBlob(leafBytes)
	rootDir := &repb.Directory{
		Files: []*repb.FileNode{
			{Name: "leaf.txt", Digest: leafDigest.ToProto()},
		},
	}
	rootDirBytes, err := proto.Marshal(rootDir)
	if err != nil {
		t.Fatalf("marshal root dir: %v", err)
	}
	rootDirDigest := digest.FromBlob(rootDirBytes)

	fake.mu.Lock()
	fake.blobs[leafDigest] = leafBytes
	fake.blobs[rootDirDigest] = rootDirBytes
	// Override the synthesized ActionResult to include an OutputDirectory
	// with ONLY RootDirectoryDigest (no TreeDigest). This is the shape the
	// fix in download.go must handle.
	fake.resultOverride = &repb.ActionResult{
		ExitCode: 0,
		OutputDirectories: []*repb.OutputDirectory{
			{
				Path:                "out",
				RootDirectoryDigest: rootDirDigest.ToProto(),
			},
		},
	}
	fake.mu.Unlock()

	ar, err := executor.Execute(action, model.ExecuteOptions{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if len(ar.OutputDirectories) != 1 {
		t.Fatalf("OutputDirectories len = %d, want 1", len(ar.OutputDirectories))
	}
	od := ar.OutputDirectories[0]

	// Both fields should be populated on the way out so callers using either
	// the Tree-blob form or the per-Directory form can resolve the result.
	if od.RootDirectoryDigest == nil {
		t.Errorf("RootDirectoryDigest = nil, want set")
	}
	if od.TreeDigest == nil {
		t.Errorf("TreeDigest = nil, want set (proxy should rebuild from per-Directory blobs)")
	}

	// All referenced blobs must now live in the local CAS.
	rd, _ := digest.NewFromProto(od.RootDirectoryDigest)
	if !casA.Has(rd) {
		t.Errorf("local CAS missing RootDirectory blob %s", rd)
	}
	if !casA.Has(leafDigest) {
		t.Errorf("local CAS missing leaf file blob %s", leafDigest)
	}
	if td, _ := digest.NewFromProto(od.TreeDigest); !casA.Has(td) {
		t.Errorf("local CAS missing rebuilt Tree blob %s", td)
	}
}

// TestUpstreamExec_RecoverFailsWhenLocalCASMissing verifies that if the
// upstream reports a missing blob we don't have locally either, Execute
// surfaces an error instead of silently succeeding or looping.
func TestUpstreamExec_RecoverFailsWhenLocalCASMissing(t *testing.T) {
	fake := newFakeUpstream(t, []byte("hello\n"))
	executor, casA := startProxy(t, fake)
	action := loadHelloAction(t, casA)

	if _, err := executor.Execute(action, model.ExecuteOptions{}); err != nil {
		t.Fatalf("first Execute: %v", err)
	}

	// Arm fake to claim a fabricated digest is missing — one we do not
	// have in the local CAS, so recovery cannot help.
	fabricated := digest.FromBlob([]byte("not-actually-an-input-bytes"))
	fake.mu.Lock()
	fake.missOnNextExecute = []digest.Digest{fabricated}
	fake.mu.Unlock()

	_, err := executor.Execute(action, model.ExecuteOptions{})
	if err == nil {
		t.Fatalf("expected error when upstream claims a blob missing that we don't have locally")
	}
}
