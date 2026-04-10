// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/actioncache"
	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/capabilities"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution"
	"go.chromium.org/build/kajiya/execution/localexec"
	"go.chromium.org/build/kajiya/execution/model"
	"go.chromium.org/build/kajiya/execution/upstreamexec"
	"go.chromium.org/build/kajiya/server"
)

const bufSize = 4 * 1024 * 1024

// countingExecutor wraps another executor and counts how many times Execute
// is called. The counter lets us assert that a frontend Kajiya served the
// second invocation from its local action cache (counter doesn't increment).
type countingExecutor struct {
	inner execution.ExecutorInterface
	count atomic.Int64
}

func (c *countingExecutor) Execute(a *model.Action, opts model.ExecuteOptions) (*repb.ActionResult, error) {
	c.count.Add(1)
	return c.inner.Execute(a, opts)
}

func (c *countingExecutor) MaxParallelism() int { return c.inner.MaxParallelism() }

// TestUpstreamExec_BufconnLoopback runs an Action through a "frontend"
// Kajiya that proxies execution to an "upstream" Kajiya — both running
// in-process over bufconn. It asserts: (1) the action runs successfully and
// the output bytes land in the frontend's local CAS; (2) a second call for
// the same action is served by the frontend's local action cache without
// reaching the upstream.
func TestUpstreamExec_BufconnLoopback(t *testing.T) {
	if _, err := exec.LookPath("nsjail"); err != nil {
		t.Skip("nsjail not found in PATH (required for upstream localexec)")
	}
	ctx := t.Context()
	baseDir := t.TempDir()

	// Server B = upstream. Local execution, no action cache, but exposes
	// CAS / ByteStream / Capabilities so the frontend can upload inputs and
	// read outputs.
	casB, err := blobstore.New(ctx, filepath.Join(baseDir, "casB"), true)
	if err != nil {
		t.Fatalf("create upstream CAS: %v", err)
	}
	leB, err := localexec.New(filepath.Join(baseDir, "execB"), casB, localexec.OverlayFS, true, false, 15*time.Minute)
	if err != nil {
		t.Fatalf("create upstream localexec: %v", err)
	}
	t.Cleanup(func() { _ = leB.Close() })
	upstreamCounter := &countingExecutor{inner: leB}

	cfg := server.Config{}
	cfg.MaxRecvMsgSize = cfg.RecommendedMaxRecvMsgSize()

	srvB := grpc.NewServer(grpc.MaxRecvMsgSize(cfg.MaxRecvMsgSize))
	capabilities.Register(srvB, cfg)
	blobstore.Register(ctx, srvB, casB, cfg, nil, nil)
	if err := execution.Register(ctx, srvB, upstreamCounter, nil, casB, nil, false); err != nil {
		t.Fatalf("register upstream execution: %v", err)
	}
	lisB := bufconn.Listen(bufSize)
	go func() { _ = srvB.Serve(lisB) }()
	t.Cleanup(func() { srvB.Stop(); _ = lisB.Close() })

	// Frontend client connection to Server B (used by upstreamexec).
	connToB, err := grpc.NewClient("passthrough://bufnetB",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lisB.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial upstream: %v", err)
	}
	t.Cleanup(func() { _ = connToB.Close() })

	// Server A = frontend. CAS + ActionCache + upstream-proxy Execution.
	casA, err := blobstore.New(ctx, filepath.Join(baseDir, "casA"), true)
	if err != nil {
		t.Fatalf("create frontend CAS: %v", err)
	}
	acA, err := actioncache.New(ctx, filepath.Join(baseDir, "acA"), casA)
	if err != nil {
		t.Fatalf("create frontend AC: %v", err)
	}
	frontendExec, err := upstreamexec.New(ctx, connToB, casA, "")
	if err != nil {
		t.Fatalf("create frontend executor: %v", err)
	}

	srvA := grpc.NewServer(grpc.MaxRecvMsgSize(cfg.MaxRecvMsgSize))
	if err := execution.Register(ctx, srvA, frontendExec, acA, casA, nil, false); err != nil {
		t.Fatalf("register frontend execution: %v", err)
	}
	lisA := bufconn.Listen(bufSize)
	go func() { _ = srvA.Serve(lisA) }()
	t.Cleanup(func() { srvA.Stop(); _ = lisA.Close() })

	connToA, err := grpc.NewClient("passthrough://bufnetA",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lisA.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial frontend: %v", err)
	}
	t.Cleanup(func() { _ = connToA.Close() })

	// Build a trivial action: write "hello\n" into out/result.txt.
	// The input root must contain `out/` so that addOutputsToTrie can find a
	// matching parent directory for the output path.
	actionDigest := putHelloAction(t, casA)

	// First call: must reach the upstream and produce the right output.
	client := repb.NewExecutionClient(connToA)
	ar1 := runOnce(t, ctx, client, actionDigest)
	if ar1.ExitCode != 0 {
		t.Fatalf("first call: exit code = %d, want 0", ar1.ExitCode)
	}
	if got := upstreamCounter.count.Load(); got != 1 {
		t.Errorf("upstream call count after first invocation = %d, want 1", got)
	}

	// Verify output content is in the frontend CAS.
	if len(ar1.OutputFiles) != 1 || ar1.OutputFiles[0].Path != "out/result.txt" {
		t.Fatalf("unexpected output files: %+v", ar1.OutputFiles)
	}
	outDigest, err := digest.NewFromProto(ar1.OutputFiles[0].Digest)
	if err != nil {
		t.Fatalf("parse output digest: %v", err)
	}
	got, err := casA.Get(outDigest)
	if err != nil {
		t.Fatalf("read output from frontend CAS: %v", err)
	}
	if want := "hello\n"; string(got) != want {
		t.Errorf("output content = %q, want %q", string(got), want)
	}

	// Second call: same action, must be served entirely by Server A's local
	// action cache, with no additional reach to the upstream.
	ar2 := runOnce(t, ctx, client, actionDigest)
	if ar2.ExitCode != 0 {
		t.Fatalf("second call: exit code = %d, want 0", ar2.ExitCode)
	}
	if got := upstreamCounter.count.Load(); got != 1 {
		t.Errorf("upstream call count after second invocation = %d, want 1 (cache hit expected)", got)
	}
	// The cached digest must match what was returned the first time.
	d1, _ := digest.NewFromProto(ar1.OutputFiles[0].Digest)
	d2, _ := digest.NewFromProto(ar2.OutputFiles[0].Digest)
	if d1 != d2 {
		t.Errorf("output digest changed between runs: first=%s second=%s", d1, d2)
	}
}

// runOnce sends a single Execute RPC and returns the final ActionResult.
func runOnce(t *testing.T, ctx context.Context, client repb.ExecutionClient, ad digest.Digest) *repb.ActionResult {
	t.Helper()
	stream, err := client.Execute(ctx, &repb.ExecuteRequest{ActionDigest: ad.ToProto()})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for {
		op, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			t.Fatal("Execute stream ended without a Done operation")
		}
		if err != nil {
			t.Fatalf("Execute recv: %v", err)
		}
		if !op.Done {
			continue
		}
		resp := &repb.ExecuteResponse{}
		if err := op.GetResponse().UnmarshalTo(resp); err != nil {
			t.Fatalf("unmarshal ExecuteResponse: %v", err)
		}
		if resp.Result == nil {
			t.Fatalf("ExecuteResponse missing Result")
		}
		return resp.Result
	}
}

// putHelloAction builds and uploads a trivial REAPI action that runs
// `/bin/sh -c "echo hello > out/result.txt"` with `out/` as an empty
// subdirectory in the input root, then returns the action digest.
func putHelloAction(t *testing.T, cas *blobstore.ContentAddressableStorage) digest.Digest {
	t.Helper()

	putProto := func(m proto.Message) *repb.Digest {
		t.Helper()
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatalf("marshal proto: %v", err)
		}
		d, err := cas.Put(b)
		if err != nil {
			t.Fatalf("put proto: %v", err)
		}
		return d.ToProto()
	}

	// Empty `out/` subdirectory.
	outDirDigest := putProto(&repb.Directory{})

	// Input root: contains only `out/`.
	rootDigest := putProto(&repb.Directory{
		Directories: []*repb.DirectoryNode{
			{Name: "out", Digest: outDirDigest},
		},
	})

	// Command: write "hello" into out/result.txt.
	cmdDigest := putProto(&repb.Command{
		Arguments:   []string{"/bin/sh", "-c", "echo hello > out/result.txt"},
		OutputPaths: []string{"out/result.txt"},
	})

	// Action references both protos. DoNotCache stays false so the second
	// call can hit the frontend's local action cache.
	actionPb := putProto(&repb.Action{
		CommandDigest:   cmdDigest,
		InputRootDigest: rootDigest,
	})
	ad, err := digest.NewFromProto(actionPb)
	if err != nil {
		t.Fatalf("parse action digest: %v", err)
	}
	return ad
}
