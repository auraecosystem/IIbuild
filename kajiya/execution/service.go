// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package execution implements the REAPI Execution service.
package execution

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sync"
	"time"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"
	errpb "google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/anypb"

	"go.chromium.org/build/kajiya/actioncache"
	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
	"go.chromium.org/build/kajiya/server"
)

// completedOpTTL is how long a finished operation's tracker is retained so
// that a client which closed its Execute stream can still reconnect via
// WaitExecution and read the result. Siso's default reconnect cycle is 1
// minute; 15 minutes leaves comfortable headroom for retries while keeping
// memory bounded. The proto cost per entry is small.
const completedOpTTL = 15 * time.Minute

// Service implements the REAPI Execution service. It also implements
// google.longrunning.Operations (read-only: GetOperation), backed by the
// same tracker map, so REAPI clients that look up the last operation stage
// after a timeout (e.g. Siso reapi/exec.go:executeOperation) get a real
// answer instead of UNIMPLEMENTED.
type Service struct {
	repb.UnimplementedExecutionServer
	longrunningpb.UnimplementedOperationsServer

	executor              ExecutorInterface
	actionCache           *actioncache.ActionCache
	cas                   *blobstore.ContentAddressableStorage
	vp                    *blobstore.VirtualPresence
	sem                   *semaphore.Weighted
	simulateExecutionTime bool

	// actionDigestDeduper merges multiple parallel requests for the same action.
	actionDigestDeduper singleflight.Group

	// trackers indexes in-flight and recently-completed operations by their
	// full operation name ("operations/<uuid>") so WaitExecution can attach
	// to an existing operation by name. Entries live for completedOpTTL
	// after their operation finishes, then are removed by an AfterFunc.
	trackers sync.Map

	// workRoot is the parent context for any work goroutine spawned from
	// Execute. It outlives individual RPC streams (so that an action
	// continues to run after a client disconnect-and-reconnect via
	// WaitExecution) but is cancelled at server shutdown.
	workRoot context.Context
}

// ExecutorInterface is an interface of Executor.
type ExecutorInterface interface {
	Execute(*model.Action, model.ExecuteOptions) (*repb.ActionResult, error)
	// MaxParallelism returns the maximum number of concurrent Execute calls
	// the service should admit. Local executors return GOMAXPROCS (actions
	// are CPU-bound on this host); the upstream proxy returns a much larger
	// value because actions don't run here — we just shepherd RPCs while
	// the upstream rate-limits its own workers. A value <= 0 is treated as
	// unbounded.
	MaxParallelism() int
}

// Register creates and registers a new Service with the given gRPC server.
//
// ctx becomes the parent of every work goroutine the service spawns. It must
// outlive individual RPC streams — Siso (and other REAPI clients) routinely
// close an Execute stream and reconnect via WaitExecution, and the action
// must keep running across the gap. Cancelling ctx at server shutdown
// signals all in-flight work goroutines to abort their semaphore waits.
//
// If simulateExecutionTime is true, cache hits will be delayed by the recorded
// execution duration to simulate realistic timing for benchmarks.
func Register(ctx context.Context, s *grpc.Server, executor ExecutorInterface, ac *actioncache.ActionCache, cas *blobstore.ContentAddressableStorage, vp *blobstore.VirtualPresence, simulateExecutionTime bool) error {
	if ctx == nil {
		return fmt.Errorf("ctx must be set")
	}
	if executor == nil {
		return fmt.Errorf("executor must be set")
	}

	if cas == nil {
		return fmt.Errorf("cas must be set")
	}

	parallelism := executor.MaxParallelism()
	if parallelism <= 0 {
		// Unbounded — pick a number large enough that the semaphore never
		// blocks in practice. Sized off GOMAXPROCS so even ~1 M action
		// peaks on a 96-core box stay under the cap.
		parallelism = 1 << 20
	}
	service := &Service{
		executor:              executor,
		actionCache:           ac,
		cas:                   cas,
		vp:                    vp,
		sem:                   semaphore.NewWeighted(int64(parallelism)),
		simulateExecutionTime: simulateExecutionTime,
		workRoot:              ctx,
	}
	slog.Info("execution service parallelism", "max", parallelism)

	repb.RegisterExecutionServer(s, service)
	longrunningpb.RegisterOperationsServer(s, service)
	return nil
}

// Metadata is a thin wrapper around server.RequestMetadata kept for the
// existing callers in this package; new code should prefer the shared helper
// directly.
func Metadata(ctx context.Context) (*repb.RequestMetadata, error) {
	return server.RequestMetadata(ctx)
}

// metadataAttrs returns slog key/value pairs for the non-empty fields of the
// supplied RequestMetadata so log lines can be correlated back to a specific
// Bazel invocation, action, target, and configuration. Empty fields are
// omitted to keep logs readable when only some metadata is present.
func metadataAttrs(md *repb.RequestMetadata) []any {
	if md == nil {
		return nil
	}
	var attrs []any
	if v := md.ToolInvocationId; v != "" {
		attrs = append(attrs, "tool_invocation_id", v)
	}
	if v := md.ActionMnemonic; v != "" {
		attrs = append(attrs, "action_mnemonic", v)
	}
	if v := md.TargetId; v != "" {
		attrs = append(attrs, "target_id", v)
	}
	if v := md.ConfigurationId; v != "" {
		attrs = append(attrs, "configuration_id", v)
	}
	if v := md.CorrelatedInvocationsId; v != "" {
		attrs = append(attrs, "correlated_invocations_id", v)
	}
	if td := md.ToolDetails; td != nil {
		if v := td.ToolName; v != "" {
			attrs = append(attrs, "tool_name", v)
		}
		if v := td.ToolVersion; v != "" {
			attrs = append(attrs, "tool_version", v)
		}
	}
	return attrs
}

// Execute kicks off (or attaches to, if a request for the same action is
// already in flight) execution of an action and streams progress to the
// client. The actual work runs in a detached goroutine so that the action
// continues to run if the client disconnects; the client (or a different
// client with the same operation name) may resume streaming via
// WaitExecution.
func (s *Service) Execute(request *repb.ExecuteRequest, executeServer repb.Execution_ExecuteServer) error {
	// Validate the request synchronously: bad input shouldn't allocate a
	// tracker or spawn a worker.
	reqMD, err := Metadata(executeServer.Context())
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "request contained invalid metadata: %v", err)
	}
	if request.DigestFunction != repb.DigestFunction_UNKNOWN && request.DigestFunction != repb.DigestFunction_SHA256 {
		return status.Errorf(codes.InvalidArgument, "hash function %q is not supported", request.DigestFunction.String())
	}
	actionDigest, err := digest.NewFromProto(request.ActionDigest)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "invalid action digest: %v", err)
	}

	opName := uuidgen.NewV7()
	trackerName := fmt.Sprintf("operations/%s", opName)

	// Initial Operation message describes the CACHE_CHECK stage. If there's
	// no action cache, the worker will overwrite this with QUEUED before any
	// subscriber observes it; otherwise it's the first thing the client
	// sees, exactly as in the original implementation.
	initialOp, err := executionStage(request.ActionDigest, opName, repb.ExecutionStage_CACHE_CHECK)
	if err != nil {
		return err
	}
	tr := newOpTracker(trackerName, initialOp)
	s.trackers.Store(trackerName, tr)

	go s.runExecution(tr, request, opName, actionDigest, reqMD)

	return tr.streamTo(executeServer.Context(), executeServer.Send)
}

// runExecution is the detached worker that drives a single operation through
// its lifecycle and updates the tracker on each transition. It returns
// nothing; subscribers observe success or failure via the tracker.
//
// The lifecycle is the same as Kajiya's pre-tracker implementation:
//
//	(optional CACHE_CHECK) -> QUEUED -> EXECUTING -> COMPLETED
//
// Errors at any stage are normalized (MissingBlobsError into a REAPI-shaped
// FailedPrecondition status; everything else into Internal) and stored on
// the tracker so any subscribed stream — including a WaitExecution that
// reconnects after the original Execute stream closed — surfaces them
// identically.
func (s *Service) runExecution(tr *opTracker, request *repb.ExecuteRequest, opName uuid.UUID, actionDigest digest.Digest, reqMD *repb.RequestMetadata) {
	start := time.Now()
	defer time.AfterFunc(completedOpTTL, func() { s.trackers.Delete(tr.name) })

	// Per-request logger: every log line emitted by this goroutine is
	// tagged with the action digest and any RequestMetadata fields the
	// client supplied (tool_invocation_id, action_mnemonic, target_id,
	// ...). Operators can correlate Kajiya logs to a specific Bazel
	// invocation and target without grepping the digest hash.
	lg := slog.Default().With("action", request.ActionDigest)
	if attrs := metadataAttrs(reqMD); len(attrs) > 0 {
		lg = lg.With(attrs...)
	}

	// Belt-and-braces: if a panic or an unhandled control-flow path leaves
	// the tracker un-finished, fail it so subscribers don't hang forever.
	defer func() {
		if r := recover(); r != nil {
			tr.advance(nil, true, status.Errorf(codes.Internal, "execution panicked: %v", r))
			lg.Error("Execute", "panic", r)
			return
		}
		_, done, _, _ := tr.snapshot()
		if !done {
			tr.advance(nil, true, status.Error(codes.Internal, "execution aborted without completion"))
		}
	}()

	// finalize records a terminal state on the tracker and emits the
	// matching log line. err is normalized to a gRPC status the same way
	// the pre-tracker implementation did. A *model.TimeoutError is special:
	// REAPI requires it to surface as a *successful* operation whose
	// ExecuteResponse carries a DEADLINE_EXCEEDED Status and the partial
	// ActionResult, not as a stream-level error.
	finalize := func(op *longrunningpb.Operation, err error) {
		duration := time.Since(start)
		if err != nil {
			var toErr *model.TimeoutError
			if errors.As(err, &toErr) {
				doneOp, oerr := executionTimedOut(request.ActionDigest, opName, toErr)
				if oerr != nil {
					oerr = status.Errorf(codes.Internal, "failed to build timeout response: %v", oerr)
					lg.Error("Execute", "duration", duration, "error", oerr)
					tr.advance(nil, true, oerr)
					return
				}
				lg.Info("Execute", "duration", duration, "timeout", toErr.Timeout)
				tr.advance(doneOp, true, nil)
				return
			}
			var mberr *blobstore.MissingBlobsError
			var iaerr *model.InvalidActionError
			var verr *model.OutputShapeViolationError
			switch {
			case errors.As(err, &mberr):
				err = formatMissingBlobsError(mberr)
			case errors.As(err, &verr):
				err = formatOutputShapeViolationError(verr)
			case errors.As(err, &iaerr):
				// Client-supplied Action/Command was malformed or unsupported on
				// this server. Use InvalidArgument so clients do not retry.
				err = status.Error(codes.InvalidArgument, iaerr.Error())
			default:
				if _, ok := status.FromError(err); !ok {
					// Any error that reaches this point and is not already a gRPC status is an
					// unexpected internal error and not due to client input. We wrap it in a
					// status error with the Internal code to ensure we signal this condition
					// correctly to the client.
					err = status.Errorf(codes.Internal, "failed to execute action: %v", err)
				}
			}
			lg.Error("Execute", "duration", duration, "error", err)
			tr.advance(nil, true, err)
			return
		}
		lg.Info("Execute", "duration", duration)
		tr.advance(op, true, nil)
	}

	// Cache check.
	if s.actionCache != nil && !request.SkipCacheLookup {
		ar, err := s.actionCache.Get(actionDigest)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			finalize(nil, fmt.Errorf("failed to get action from cache: %w", err))
			return
		}
		if ar != nil {
			s.markProduced(reqMD, ar)
			cached := true
			if s.simulateExecutionTime {
				if err := s.simulateCacheHit(s.workRoot, ar); err != nil {
					finalize(nil, err)
					return
				}
				cached = false
			}
			doneOp, err := executionComplete(request.ActionDigest, opName, ar, cached)
			if err != nil {
				finalize(nil, err)
				return
			}
			finalize(doneOp, nil)
			return
		}
	}

	// Cache miss: load the action proto and run it.
	action, err := model.LoadAction(actionDigest, s.cas)
	if err != nil {
		finalize(nil, err)
		return
	}

	queuedAt := time.Now()
	queuedOp, err := executionStage(request.ActionDigest, opName, repb.ExecutionStage_QUEUED)
	if err != nil {
		finalize(nil, err)
		return
	}
	tr.advance(queuedOp, false, nil)

	// Per the REAPI spec, requests for the same action may be merged unless
	// DoNotCache is set. The dedup is over the *executor.Execute call*, not
	// over the trackers — every Execute caller still has its own opName and
	// tracker, but the underlying action runs once.
	dedupKey := actionDigest.Hash
	if action.DoNotCache {
		dedupKey = opName.String()
	}

	// Each tracker advances to EXECUTING independently — even deduped
	// waiters see the EXECUTING stage on their stream, which the
	// pre-tracker implementation skipped for them.
	executingOp, err := executionStage(request.ActionDigest, opName, repb.ExecutionStage_EXECUTING)
	if err != nil {
		finalize(nil, err)
		return
	}
	tr.advance(executingOp, false, nil)

	result, err, _ := s.actionDigestDeduper.Do(dedupKey, func() (any, error) {
		// sem.Acquire uses workRoot rather than any per-RPC context: the
		// worker must not abort just because the original Execute caller
		// disconnected. workRoot is cancelled at server shutdown.
		if err := s.sem.Acquire(s.workRoot, 1); err != nil {
			return nil, err
		}
		defer s.sem.Release(1)

		var inlineOutputs map[string]struct{}
		if len(request.InlineOutputFiles) > 0 {
			inlineOutputs = make(map[string]struct{}, len(request.InlineOutputFiles))
			for _, p := range request.InlineOutputFiles {
				inlineOutputs[p] = struct{}{}
			}
		}
		ar, err := s.executor.Execute(action, model.ExecuteOptions{
			SkipCacheLookup:   request.SkipCacheLookup,
			QueuedTimestamp:   queuedAt,
			InlineStdout:      request.InlineStdout,
			InlineStderr:      request.InlineStderr,
			InlineOutputFiles: inlineOutputs,
		})
		if err != nil {
			return nil, err
		}

		// Cache only successful results: a non-zero exit may be transient.
		if !action.DoNotCache && s.actionCache != nil && ar.ExitCode == 0 {
			if perr := s.actionCache.Put(action.ActionDigest, ar); perr != nil {
				lg.Error("failed to put action into cache", "error", perr)
			}
		}
		return ar, nil
	})
	if err != nil {
		finalize(nil, err)
		return
	}

	ar := result.(*repb.ActionResult)
	s.markProduced(reqMD, ar)
	doneOp, err := executionComplete(request.ActionDigest, opName, ar, false)
	if err != nil {
		finalize(nil, err)
		return
	}
	finalize(doneOp, nil)
}

// markProduced records the blobs an ActionResult references as virtually
// present for the request's tool_invocation_id, so the client can fetch them
// via subsequent BatchReadBlobs / Read calls in --simulate_empty_cas mode.
// No-op when the simulate flag is off (s.vp == nil) or when no action cache
// is wired up (we can't compute the referenced-blobs set without it; in
// practice both are wired together).
func (s *Service) markProduced(reqMD *repb.RequestMetadata, ar *repb.ActionResult) {
	if s.vp == nil || s.actionCache == nil {
		return
	}
	blobs, err := s.actionCache.ReferencedBlobs(ar)
	if err != nil {
		// A missing referenced blob here means the result we're about to
		// hand the client is internally inconsistent; that's a separate
		// bug, not something to suppress in simulate mode. We still mark
		// whatever subset ReferencedBlobs returned before erroring so the
		// client can at least make partial progress.
		slog.Warn("ReferencedBlobs failed during markProduced", "error", err)
	}
	invID := ""
	if reqMD != nil {
		invID = reqMD.ToolInvocationId
	}
	s.vp.MarkPresent(invID, blobs...)
}

// Return the list of missing blobs as a "FailedPrecondition" error as described in the Remote
// Execution API.
func formatMissingBlobsError(e *blobstore.MissingBlobsError) error {
	violations := make([]*errpb.PreconditionFailure_Violation, 0, len(e.Blobs))
	for _, b := range e.Blobs {
		violations = append(violations, &errpb.PreconditionFailure_Violation{
			Type:    "MISSING",
			Subject: fmt.Sprintf("blobs/%s/%d", b.Hash, b.Size),
		})
	}

	st, err := status.New(codes.FailedPrecondition, "missing blobs").WithDetails(&errpb.PreconditionFailure{
		Violations: violations,
	})
	if err != nil {
		return status.Errorf(codes.Internal, "failed to create status: %v", err)
	}
	return st.Err()
}

// Return the set of output shape violations as a "FailedPrecondition" error,
// mirroring formatMissingBlobsError. The violation slice is already in the
// REAPI PreconditionFailure_Violation shape; we only need to wrap it in a
// PreconditionFailure detail and attach it to a FailedPrecondition status.
func formatOutputShapeViolationError(e *model.OutputShapeViolationError) error {
	st, err := status.New(codes.FailedPrecondition, "output shape violations").WithDetails(&errpb.PreconditionFailure{
		Violations: e.Violations,
	})
	if err != nil {
		return status.Errorf(codes.Internal, "failed to create status: %v", err)
	}
	return st.Err()
}

// executionStage returns an Operation message with an update on the current state of opName
func executionStage(actionDigest *repb.Digest, opName uuid.UUID, stage repb.ExecutionStage_Value) (*longrunningpb.Operation, error) {
	md, err := anypb.New(&repb.ExecuteOperationMetadata{
		ActionDigest: actionDigest,
		Stage:        stage,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal metadata: %w", err)
	}
	return &longrunningpb.Operation{
		Name:     fmt.Sprintf("operations/%s", opName),
		Metadata: md,
		Done:     false,
	}, nil
}

// executionComplete returns an Operation message with the final ExecuteResponse for an action
func executionComplete(actionDigest *repb.Digest, opName uuid.UUID, r *repb.ActionResult, cached bool) (*longrunningpb.Operation, error) {
	op, err := executionStage(actionDigest, opName, repb.ExecutionStage_COMPLETED)
	if err != nil {
		return nil, err
	}

	// Put the action result into an Any-wrapped ExecuteResponse.
	resp, err := anypb.New(&repb.ExecuteResponse{
		Result:       r,
		CachedResult: cached,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal response: %w", err)
	}

	// Wrap the proto in another proto and return it.
	op.Done = true
	op.Result = &longrunningpb.Operation_Response{
		Response: resp,
	}
	return op, nil
}

// executionTimedOut returns a Done Operation whose ExecuteResponse carries
// the partial ActionResult captured before the kill and a DEADLINE_EXCEEDED
// Status, as required by REAPI when an action exceeds its timeout.
func executionTimedOut(actionDigest *repb.Digest, opName uuid.UUID, toErr *model.TimeoutError) (*longrunningpb.Operation, error) {
	op, err := executionStage(actionDigest, opName, repb.ExecutionStage_COMPLETED)
	if err != nil {
		return nil, err
	}

	st := status.New(codes.DeadlineExceeded, fmt.Sprintf("action exceeded timeout of %s", toErr.Timeout))
	resp, err := anypb.New(&repb.ExecuteResponse{
		Result: toErr.Result,
		Status: st.Proto(),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal response: %w", err)
	}

	op.Done = true
	op.Result = &longrunningpb.Operation_Response{
		Response: resp,
	}
	return op, nil
}

// simulateCacheHit blocks for the cached action's recorded worker duration so
// benchmarks see realistic timing on cache hits. It acquires the execution
// semaphore so simulated cache hits compete for worker slots the same way a
// real execution would.
func (s *Service) simulateCacheHit(ctx context.Context, ar *repb.ActionResult) error {
	md := ar.GetExecutionMetadata()
	if md == nil || md.WorkerStartTimestamp == nil || md.WorkerCompletedTimestamp == nil {
		slog.Warn("simulate_execution_time: cached result has no timing metadata, returning immediately")
		return nil
	}

	workerDuration := md.WorkerCompletedTimestamp.AsTime().Sub(md.WorkerStartTimestamp.AsTime())
	if workerDuration <= 0 {
		slog.Warn("simulate_execution_time: cached result has non-positive worker duration, returning immediately",
			"duration", workerDuration)
		return nil
	}

	if err := s.sem.Acquire(ctx, 1); err != nil {
		return err
	}
	defer s.sem.Release(1)

	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(workerDuration):
		return nil
	}
}

// WaitExecution attaches to an in-flight or recently-completed operation and
// streams its progress to the client. This is what REAPI clients use to
// resume after a transient stream disconnect: they captured the operation
// name from the original Execute response and now want to keep watching it
// without restarting the action.
//
// Returns NotFound if the named operation isn't (or is no longer) tracked —
// either it never existed, or it completed and its TTL has elapsed. The
// client should retry via Execute in that case.
func (s *Service) WaitExecution(request *repb.WaitExecutionRequest, executionServer repb.Execution_WaitExecutionServer) error {
	v, ok := s.trackers.Load(request.GetName())
	if !ok {
		return status.Errorf(codes.NotFound, "operation %q not found", request.GetName())
	}
	return v.(*opTracker).streamTo(executionServer.Context(), executionServer.Send)
}

// GetOperation returns the latest snapshot of a tracked operation. Clients
// (e.g. Siso reapi/exec.go on a cmd.Timeout) use this to learn the last
// observed ExecutionStage when their streaming RPC has timed out.
//
// Returns NotFound on the same conditions as WaitExecution. The other
// Operations RPCs (List/Delete/Cancel/WaitOperation) remain Unimplemented.
func (s *Service) GetOperation(_ context.Context, request *longrunningpb.GetOperationRequest) (*longrunningpb.Operation, error) {
	v, ok := s.trackers.Load(request.GetName())
	if !ok {
		return nil, status.Errorf(codes.NotFound, "operation %q not found", request.GetName())
	}
	op, _, _, _ := v.(*opTracker).snapshot()
	if op == nil {
		return nil, status.Errorf(codes.NotFound, "operation %q has no state", request.GetName())
	}
	return op, nil
}
