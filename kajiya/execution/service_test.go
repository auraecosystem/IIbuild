// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execution

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"golang.org/x/sync/semaphore"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

const testBufSize = 4 * 1024 * 1024

// opStream abstracts over both Execute and WaitExecution client streams,
// which differ only in their generated type but share the Recv signature
// the tests need.
type opStream interface {
	Recv() (*longrunningpb.Operation, error)
}

// TestExecuteCancelThenWaitExecution exercises Siso's reconnect pattern:
// the client opens an Execute stream, captures the operation name from
// the first response, cancels the stream, then attaches via WaitExecution
// using the same name. The action must continue to run across the gap
// and the WaitExecution stream must deliver the final ExecuteResponse.
func TestExecuteCancelThenWaitExecution(t *testing.T) {
	exec := newControlledExecutor()
	client, cas := startTestService(t, exec)
	actionDigest := putTrivialAction(t, cas)

	// First Execute stream: capture the operation name from the first
	// response, then cancel before the executor unblocks.
	execCtx, execCancel := context.WithCancel(t.Context())
	stream1, err := client.Execute(execCtx, &repb.ExecuteRequest{
		ActionDigest:    actionDigest.ToProto(),
		SkipCacheLookup: true,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	op, err := stream1.Recv()
	if err != nil {
		t.Fatalf("first Recv: %v", err)
	}
	opName := op.GetName()
	if opName == "" {
		t.Fatalf("first response had empty operation name")
	}
	execCancel()

	// Drain stream1 until it errors. We just need to let gRPC observe
	// the cancellation; the responses we may or may not see don't matter.
	for {
		if _, err := stream1.Recv(); err != nil {
			break
		}
	}

	// Reconnect via WaitExecution with the captured name. The executor is
	// still blocked, so the worker has not yet completed.
	waitStream, err := client.WaitExecution(t.Context(), &repb.WaitExecutionRequest{Name: opName})
	if err != nil {
		t.Fatalf("WaitExecution: %v", err)
	}

	// Let the worker proceed and confirm the WaitExecution stream
	// receives a Done operation carrying our test ActionResult.
	exec.releaseOnce(&repb.ActionResult{ExitCode: 42, StdoutRaw: []byte("hello")})

	final := drainToDone(t, waitStream)
	if final.GetName() != opName {
		t.Errorf("final op name = %q, want %q", final.GetName(), opName)
	}
	resp := unwrapResponse(t, final)
	if resp.Result.ExitCode != 42 || string(resp.Result.StdoutRaw) != "hello" {
		t.Errorf("ActionResult = %+v, want ExitCode=42 StdoutRaw=\"hello\"", resp.Result)
	}
}

// TestExecuteTimeoutBecomesDeadlineExceeded: when an executor returns a
// model.TimeoutError, the service must surface it as a *successful*
// Operation whose ExecuteResponse carries the partial ActionResult and a
// Status with code DEADLINE_EXCEEDED. REAPI clients distinguish "action
// timed out" from generic execution failures via this Status field.
func TestExecuteTimeoutBecomesDeadlineExceeded(t *testing.T) {
	exec := newControlledExecutor()
	client, cas := startTestService(t, exec)
	actionDigest := putTrivialAction(t, cas)

	stream, err := client.Execute(t.Context(), &repb.ExecuteRequest{
		ActionDigest:    actionDigest.ToProto(),
		SkipCacheLookup: true,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	partial := &repb.ActionResult{
		ExitCode:  -1,
		StdoutRaw: []byte("partial-out"),
		StderrRaw: []byte("partial-err"),
	}
	exec.releaseErr(&model.TimeoutError{
		Result:  partial,
		Timeout: 250 * time.Millisecond,
	})

	final := drainToDone(t, stream)
	resp := unwrapResponse(t, final)

	if resp.Status == nil {
		t.Fatalf("ExecuteResponse.Status is nil; want DEADLINE_EXCEEDED")
	}
	if got, want := codes.Code(resp.Status.Code), codes.DeadlineExceeded; got != want {
		t.Errorf("ExecuteResponse.Status.Code = %v, want %v", got, want)
	}
	if resp.Result.ExitCode != -1 {
		t.Errorf("Result.ExitCode = %d, want -1", resp.Result.ExitCode)
	}
	if string(resp.Result.StdoutRaw) != "partial-out" || string(resp.Result.StderrRaw) != "partial-err" {
		t.Errorf("partial output not preserved: stdout=%q stderr=%q",
			resp.Result.StdoutRaw, resp.Result.StderrRaw)
	}
}

// TestWaitExecutionUnknownReturnsNotFound: WaitExecution against a name
// that was never seen (or whose TTL expired) must return NotFound so that
// the client knows to fall back to a fresh Execute.
func TestWaitExecutionUnknownReturnsNotFound(t *testing.T) {
	exec := newControlledExecutor()
	client, _ := startTestService(t, exec)

	stream, err := client.WaitExecution(t.Context(), &repb.WaitExecutionRequest{
		Name: "operations/does-not-exist",
	})
	if err != nil {
		t.Fatalf("WaitExecution: %v", err)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.NotFound {
		t.Fatalf("Recv err = %v, want NotFound", err)
	}
}

// TestWaitExecutionConcurrent: a WaitExecution caller that joins while the
// original Execute stream is still alive must observe the same final
// result, independently of the original caller.
func TestWaitExecutionConcurrent(t *testing.T) {
	exec := newControlledExecutor()
	client, cas := startTestService(t, exec)
	actionDigest := putTrivialAction(t, cas)

	stream1, err := client.Execute(t.Context(), &repb.ExecuteRequest{
		ActionDigest:    actionDigest.ToProto(),
		SkipCacheLookup: true,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	op, err := stream1.Recv()
	if err != nil {
		t.Fatalf("first Recv: %v", err)
	}
	opName := op.GetName()

	stream2, err := client.WaitExecution(t.Context(), &repb.WaitExecutionRequest{Name: opName})
	if err != nil {
		t.Fatalf("WaitExecution: %v", err)
	}

	exec.releaseOnce(&repb.ActionResult{ExitCode: 7})

	final1 := drainToDone(t, stream1)
	final2 := drainToDone(t, stream2)

	r1 := unwrapResponse(t, final1)
	r2 := unwrapResponse(t, final2)
	if r1.Result.ExitCode != 7 || r2.Result.ExitCode != 7 {
		t.Errorf("exit codes: stream1=%d stream2=%d, want both 7", r1.Result.ExitCode, r2.Result.ExitCode)
	}
}

// TestServiceParallelism_RespectsExecutorCap verifies the service caps
// concurrent Execute calls at executor.MaxParallelism(). With cap=2 and
// 5 simultaneous Execute requests, no more than 2 may be in the executor
// at once until earlier calls complete.
func TestServiceParallelism_RespectsExecutorCap(t *testing.T) {
	exec := newControlledExecutor()
	exec.releases = make(chan execResult, 5)
	exec.maxParallelism = 2

	var inFlight atomic.Int32
	var peak atomic.Int32
	exec.observeEnter = func() {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
	}
	exec.observeExit = func() { inFlight.Add(-1) }

	client, cas := startTestService(t, exec)

	// Distinct action digests so the service's singleflight dedup
	// doesn't collapse them into a single executor.Execute call.
	const n = 5
	streams := make([]repb.Execution_ExecuteClient, n)
	for i := range n {
		ad := putActionWithTag(t, cas, fmt.Sprintf("tag%d", i))
		s, err := client.Execute(t.Context(), &repb.ExecuteRequest{
			ActionDigest:    ad.ToProto(),
			SkipCacheLookup: true,
		})
		if err != nil {
			t.Fatalf("Execute %d: %v", i, err)
		}
		streams[i] = s
	}

	// Wait until every Execute caller's request goroutine is at least
	// past the CACHE_CHECK / QUEUED / EXECUTING handshakes — at this point
	// any caller permitted past the semaphore is calling controlledExecutor.
	// Pump enough operations and only then release.
	deadline := time.Now().Add(3 * time.Second)
	for inFlight.Load() < int32(exec.maxParallelism) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	for range n {
		exec.releaseOnce(&repb.ActionResult{ExitCode: 0})
	}
	for _, s := range streams {
		drainToDone(t, s)
	}

	if got := peak.Load(); got > int32(exec.maxParallelism) {
		t.Errorf("peak in-flight = %d, want <= %d", got, exec.maxParallelism)
	}
	if got := peak.Load(); got != int32(exec.maxParallelism) {
		t.Errorf("peak in-flight = %d, want exactly %d (semaphore should saturate)", got, exec.maxParallelism)
	}
}

// TestGetOperationUnknownReturnsNotFound: GetOperation against an unknown
// name behaves like WaitExecution — NotFound, never UNIMPLEMENTED. Siso's
// reapi/exec.go calls GetOperation when a streaming RPC times out; if we
// returned UNIMPLEMENTED here, the wrapping in Siso would mask the real
// DeadlineExceeded and break its outer retry loop.
func TestGetOperationUnknownReturnsNotFound(t *testing.T) {
	exec := newControlledExecutor()
	conn, _ := startTestConn(t, exec)
	ops := longrunningpb.NewOperationsClient(conn)

	_, err := ops.GetOperation(t.Context(), &longrunningpb.GetOperationRequest{
		Name: "operations/does-not-exist",
	})
	if got, want := status.Code(err), codes.NotFound; got != want {
		t.Fatalf("GetOperation err code = %v, want %v (err=%v)", got, want, err)
	}
}

// TestGetOperationReturnsLatestSnapshot: GetOperation on an in-flight
// operation returns the most recently advanced Operation message (not Done),
// and returns the Done operation once execution completes.
func TestGetOperationReturnsLatestSnapshot(t *testing.T) {
	exec := newControlledExecutor()
	conn, cas := startTestConn(t, exec)
	actionDigest := putTrivialAction(t, cas)
	execClient := repb.NewExecutionClient(conn)
	ops := longrunningpb.NewOperationsClient(conn)

	stream, err := execClient.Execute(t.Context(), &repb.ExecuteRequest{
		ActionDigest:    actionDigest.ToProto(),
		SkipCacheLookup: true,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	op, err := stream.Recv()
	if err != nil {
		t.Fatalf("first Recv: %v", err)
	}
	opName := op.GetName()

	// While the worker is still blocked in controlledExecutor, GetOperation
	// must return a non-Done snapshot for the same name.
	got, err := ops.GetOperation(t.Context(), &longrunningpb.GetOperationRequest{Name: opName})
	if err != nil {
		t.Fatalf("GetOperation in-flight: %v", err)
	}
	if got.GetName() != opName {
		t.Errorf("in-flight op name = %q, want %q", got.GetName(), opName)
	}
	if got.GetDone() {
		t.Errorf("in-flight op was Done; want not done")
	}

	// Release the worker, drain to completion, then re-query: GetOperation
	// must now report Done with an ExecuteResponse carrying our result.
	exec.releaseOnce(&repb.ActionResult{ExitCode: 9})
	final := drainToDone(t, stream)
	if !final.GetDone() {
		t.Fatalf("stream final op not Done")
	}

	got, err = ops.GetOperation(t.Context(), &longrunningpb.GetOperationRequest{Name: opName})
	if err != nil {
		t.Fatalf("GetOperation completed: %v", err)
	}
	if !got.GetDone() {
		t.Errorf("completed op was not Done")
	}
	resp := unwrapResponse(t, got)
	if resp.Result.ExitCode != 9 {
		t.Errorf("ExecuteResponse.Result.ExitCode = %d, want 9", resp.Result.ExitCode)
	}
}

// startTestService spins up an in-memory gRPC server hosting an Execution
// service backed by exec, plus a client connection to it. The service
// runs without an action cache so test actions don't accidentally
// short-circuit through CACHE_CHECK on a re-run.
func startTestService(t *testing.T, exec *controlledExecutor) (repb.ExecutionClient, *blobstore.ContentAddressableStorage) {
	t.Helper()
	conn, cas := startTestConn(t, exec)
	return repb.NewExecutionClient(conn), cas
}

// startTestConn is the building block for startTestService; tests that need
// a sibling client (e.g. OperationsClient for GetOperation) use this directly.
func startTestConn(t *testing.T, exec *controlledExecutor) (*grpc.ClientConn, *blobstore.ContentAddressableStorage) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	cas, err := blobstore.New(ctx, filepath.Join(t.TempDir(), "cas"), true)
	if err != nil {
		t.Fatalf("create CAS: %v", err)
	}

	lis := bufconn.Listen(testBufSize)
	srv := grpc.NewServer()
	if err := Register(ctx, srv, exec, nil, cas, nil, false); err != nil {
		t.Fatalf("register service: %v", err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })

	conn, err := grpc.NewClient("passthrough://bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial bufconn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return conn, cas
}

// controlledExecutor is an ExecutorInterface whose Execute call blocks
// until the test pushes a result into releases. Each test only triggers
// one execution, so single-shot is sufficient.
type controlledExecutor struct {
	releases       chan execResult
	maxParallelism int
	observeEnter   func()
	observeExit    func()
}

type execResult struct {
	ar  *repb.ActionResult
	err error
}

func newControlledExecutor() *controlledExecutor {
	return &controlledExecutor{releases: make(chan execResult, 1)}
}

// MaxParallelism: tests default to unbounded so the service's semaphore is
// effectively transparent. Override per-test via the maxParallelism field
// to exercise the cap.
func (c *controlledExecutor) MaxParallelism() int { return c.maxParallelism }

func (c *controlledExecutor) Execute(_ *model.Action, _ model.ExecuteOptions) (*repb.ActionResult, error) {
	if c.observeEnter != nil {
		c.observeEnter()
	}
	if c.observeExit != nil {
		defer c.observeExit()
	}
	r, ok := <-c.releases
	if !ok {
		return nil, errors.New("controlledExecutor: releases channel closed")
	}
	return r.ar, r.err
}

func (c *controlledExecutor) releaseOnce(ar *repb.ActionResult) {
	c.releases <- execResult{ar: ar}
}

func (c *controlledExecutor) releaseErr(err error) {
	c.releases <- execResult{err: err}
}

// putTrivialAction uploads the smallest valid Action that LoadAction will
// accept: empty input root, a no-op command with no output paths.
func putTrivialAction(t *testing.T, cas *blobstore.ContentAddressableStorage) digest.Digest {
	t.Helper()
	return putActionWithTag(t, cas, "")
}

// putActionWithTag is like putTrivialAction but appends tag as an extra arg
// to the command, producing a distinct action digest. Tests that need
// multiple actions in the same CAS without singleflight dedup use this.
func putActionWithTag(t *testing.T, cas *blobstore.ContentAddressableStorage, tag string) digest.Digest {
	t.Helper()
	put := func(m proto.Message) *repb.Digest {
		t.Helper()
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		d, err := cas.Put(b)
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		return d.ToProto()
	}
	rootDigest := put(&repb.Directory{})
	args := []string{"/bin/true"}
	if tag != "" {
		args = append(args, tag)
	}
	cmdDigest := put(&repb.Command{Arguments: args})
	actionPb := put(&repb.Action{CommandDigest: cmdDigest, InputRootDigest: rootDigest})
	d, err := digest.NewFromProto(actionPb)
	if err != nil {
		t.Fatalf("parse action digest: %v", err)
	}
	return d
}

// drainToDone reads from stream until it sees a Done operation, returning
// it. Fails the test on timeout, unexpected EOF, or non-EOF errors.
func drainToDone(t *testing.T, stream opStream) *longrunningpb.Operation {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("drainToDone: timed out waiting for Done op")
		}
		op, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			t.Fatalf("drainToDone: stream ended without Done op")
		}
		if err != nil {
			t.Fatalf("drainToDone: Recv: %v", err)
		}
		if op.GetDone() {
			return op
		}
	}
}

// unwrapResponse extracts the ExecuteResponse from a Done Operation.
func unwrapResponse(t *testing.T, op *longrunningpb.Operation) *repb.ExecuteResponse {
	t.Helper()
	respAny := op.GetResponse()
	if respAny == nil {
		t.Fatalf("Done op missing Response (error=%v)", op.GetError())
	}
	var resp repb.ExecuteResponse
	if err := proto.Unmarshal(respAny.Value, &resp); err != nil {
		t.Fatalf("unmarshal ExecuteResponse: %v", err)
	}
	if resp.Result == nil {
		t.Fatalf("ExecuteResponse missing Result")
	}
	return &resp
}

func TestSimulateCacheHit_SleepsForWorkerDuration(t *testing.T) {
	s := &Service{
		sem: semaphore.NewWeighted(1),
	}
	now := time.Now()
	ar := &repb.ActionResult{
		ExecutionMetadata: &repb.ExecutedActionMetadata{
			WorkerStartTimestamp:     timestamppb.New(now),
			WorkerCompletedTimestamp: timestamppb.New(now.Add(50 * time.Millisecond)),
		},
	}

	start := time.Now()
	if err := s.simulateCacheHit(t.Context(), ar); err != nil {
		t.Fatalf("simulateCacheHit() returned error: %v", err)
	}
	if got, want := time.Since(start), 50*time.Millisecond; got < want {
		t.Errorf("simulateCacheHit() took %v, want at least %v", got, want)
	}
}

func TestSimulateCacheHit_NilMetadata(t *testing.T) {
	s := &Service{
		sem: semaphore.NewWeighted(1),
	}
	ar := &repb.ActionResult{}

	if err := s.simulateCacheHit(t.Context(), ar); err != nil {
		t.Fatalf("simulateCacheHit() returned error: %v", err)
	}
}

func TestSimulateCacheHit_MissingTimestamps(t *testing.T) {
	s := &Service{
		sem: semaphore.NewWeighted(1),
	}
	ar := &repb.ActionResult{
		ExecutionMetadata: &repb.ExecutedActionMetadata{},
	}

	if err := s.simulateCacheHit(t.Context(), ar); err != nil {
		t.Fatalf("simulateCacheHit() returned error: %v", err)
	}
}

func TestSimulateCacheHit_NonPositiveDuration(t *testing.T) {
	s := &Service{
		sem: semaphore.NewWeighted(1),
	}
	now := time.Now()
	ar := &repb.ActionResult{
		ExecutionMetadata: &repb.ExecutedActionMetadata{
			WorkerStartTimestamp:     timestamppb.New(now.Add(time.Second)),
			WorkerCompletedTimestamp: timestamppb.New(now),
		},
	}

	if err := s.simulateCacheHit(t.Context(), ar); err != nil {
		t.Fatalf("simulateCacheHit() returned error: %v", err)
	}
}

func TestSimulateCacheHit_ContextCancelled(t *testing.T) {
	s := &Service{
		sem: semaphore.NewWeighted(1),
	}
	now := time.Now()
	ar := &repb.ActionResult{
		ExecutionMetadata: &repb.ExecutedActionMetadata{
			WorkerStartTimestamp:     timestamppb.New(now),
			WorkerCompletedTimestamp: timestamppb.New(now.Add(10 * time.Second)),
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := s.simulateCacheHit(ctx, ar); err == nil {
		t.Fatal("simulateCacheHit() returned nil error for cancelled context, want error")
	}
}

func TestSimulateCacheHit_AcquiresSemaphore(t *testing.T) {
	s := &Service{
		sem: semaphore.NewWeighted(1),
	}
	now := time.Now()
	ar := &repb.ActionResult{
		ExecutionMetadata: &repb.ExecutedActionMetadata{
			WorkerStartTimestamp:     timestamppb.New(now),
			WorkerCompletedTimestamp: timestamppb.New(now.Add(200 * time.Millisecond)),
		},
	}

	// Pre-acquire the semaphore so simulateCacheHit blocks.
	s.sem.Acquire(t.Context(), 1)

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	if err := s.simulateCacheHit(ctx, ar); err == nil {
		t.Fatal("simulateCacheHit() returned nil error when semaphore is exhausted, want context deadline exceeded")
	}
}
