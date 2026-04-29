// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package upstreamexec implements an execution backend that proxies the
// REAPI Execute call to an upstream REAPI service (e.g. Google RBE) instead
// of running the action locally.
//
// The proxy uploads any blobs the upstream is missing, calls Execute, then
// downloads every output blob into the local CAS so subsequent action-cache
// hits (served by the surrounding kajiya.execution.Service) can be satisfied
// without contacting the upstream again.
package upstreamexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	errdetailpb "google.golang.org/genproto/googleapis/rpc/errdetails"
	rpcstatuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

// defaultMaxBatchSize is used when GetCapabilities doesn't surface a value
// (or fails). 3 MiB stays under the gRPC 4 MiB default with headroom for
// proto framing overhead in BatchUpdateBlobs/BatchReadBlobs.
const defaultMaxBatchSize = 3 * 1024 * 1024

// Executor implements execution.ExecutorInterface by forwarding Execute to
// an upstream REAPI service. Inputs are uploaded from the local CAS to the
// upstream CAS as needed; outputs are downloaded back into the local CAS
// before the result is returned to the caller.
type Executor struct {
	conn         *grpc.ClientConn
	cas          *blobstore.ContentAddressableStorage
	instanceName string

	casClient    repb.ContentAddressableStorageClient
	execClient   repb.ExecutionClient
	bsClient     bspb.ByteStreamClient

	// maxBatchSize bounds the total payload size of a single BatchUpdateBlobs
	// or BatchReadBlobs request. Sourced from the upstream capabilities at
	// New time; falls back to defaultMaxBatchSize.
	maxBatchSize int64

	// knownPresent memoizes digests we've confirmed live in the upstream
	// CAS — either because FindMissingBlobs reported them as present or
	// because we successfully uploaded them. The map only ever stores
	// `true`; absence means "unknown, must check". Skipping known-present
	// digests on subsequent Execute calls eliminates the bulk of
	// FindMissingBlobs traffic for builds with high blob reuse (Chrome:
	// ~96% upload traffic reduction in Siso, see chromium-review 6347896).
	// If the upstream reports a cached digest as missing at Execute time
	// (e.g. RBE TTL eviction), Execute invalidates it and re-uploads.
	knownPresent sync.Map
}

// New constructs an Executor over an existing gRPC connection. The connection
// is owned by the caller and is not closed by the Executor.
//
// instanceName is the REAPI instance name to forward (e.g.
// "projects/foo/instances/default_instance"). It may be empty for backends
// that don't use instance names (some local REAPI servers).
func New(ctx context.Context, conn *grpc.ClientConn, cas *blobstore.ContentAddressableStorage, instanceName string) (*Executor, error) {
	if conn == nil {
		return nil, fmt.Errorf("upstreamexec.New: conn must not be nil")
	}
	if cas == nil {
		return nil, fmt.Errorf("upstreamexec.New: cas must not be nil")
	}
	e := &Executor{
		conn:         conn,
		cas:          cas,
		instanceName: instanceName,
		casClient:    repb.NewContentAddressableStorageClient(conn),
		execClient:   repb.NewExecutionClient(conn),
		bsClient:     bspb.NewByteStreamClient(conn),
		maxBatchSize: defaultMaxBatchSize,
	}

	// Probe the upstream with GetCapabilities. This doubles as a reachability
	// and auth check: if creds are missing or the endpoint is wrong, we want
	// to fail startup loudly rather than register the service and have every
	// subsequent Execute fail. Unimplemented is the one tolerated outcome —
	// some minimal local REAPI servers don't expose Capabilities, and the
	// default batch size is safe for them.
	caps, err := repb.NewCapabilitiesClient(conn).GetCapabilities(ctx, &repb.GetCapabilitiesRequest{
		InstanceName: instanceName,
	})
	switch {
	case err == nil:
		if caps.CacheCapabilities != nil && caps.CacheCapabilities.MaxBatchTotalSizeBytes > 0 {
			// Use min(server limit, default) — the default is already a safe
			// ceiling for our gRPC channel.
			if caps.CacheCapabilities.MaxBatchTotalSizeBytes < defaultMaxBatchSize {
				e.maxBatchSize = caps.CacheCapabilities.MaxBatchTotalSizeBytes
			}
		}
	case status.Code(err) == codes.Unimplemented:
		slog.Warn("upstreamexec: upstream does not implement GetCapabilities; using default batch size", "error", err)
	default:
		return nil, fmt.Errorf("upstreamexec.New: GetCapabilities probe failed: %w", err)
	}

	return e, nil
}

// MaxParallelism implements execution.ExecutorInterface. The proxy doesn't
// run actions on this host — each in-flight Execute is a handful of gRPC
// streams to the upstream and some bookkeeping. The upstream rate-limits its
// own workers, so capping here would just queue REAPI requests behind a
// CPU-sized semaphore for no reason. Returning 0 selects the service's
// "effectively unbounded" default.
func (e *Executor) MaxParallelism() int { return 0 }

// Execute implements execution.ExecutorInterface. It uploads any blobs the
// upstream is missing, calls Execute upstream, and pulls every output blob
// into the local CAS before returning. The upstream's ActionCache is
// consulted by the upstream itself unless opts.SkipCacheLookup is true, in
// which case we forward that flag so the caller's "force re-execution"
// intent reaches the upstream too.
func (e *Executor) Execute(action *model.Action, opts model.ExecuteOptions) (*repb.ActionResult, error) {
	// ExecutorInterface doesn't thread a request context through, so use a
	// background context. This means a client hanging up doesn't kill the
	// upstream call — accepted v1 limitation; see plan for follow-up.
	ctx := context.Background()

	// Phase 1: ensure the upstream has every blob this action needs.
	//
	// Each input digest falls into one of three buckets:
	//   - already known-present: nothing to do.
	//   - currently being uploaded by another goroutine: wait for them.
	//   - we just claimed ownership: FindMissing + upload as needed.
	//
	// This dedup means concurrent Execute calls with overlapping inputs do
	// not double up on FindMissingBlobs RPCs or BatchUpdateBlobs uploads.
	inputs := collectInputDigests(action)
	newBlobs, pendingBlobs := e.claimDigests(inputs)
	// Anything still in newBlobs at function exit means we bailed out without
	// resolving the claim (typically an early return after an RPC error).
	// Treat as failure so waiters don't deadlock.
	defer e.settleAll(newBlobs, errUploadAborted)

	if err := e.uploadClaimed(ctx, newBlobs); err != nil {
		return nil, err
	}
	if err := waitPending(ctx, pendingBlobs); err != nil {
		return nil, err
	}

	// Phase 2: forward Execute and wait for the final ExecuteResponse. If the
	// upstream rejects with FAILED_PRECONDITION/MISSING (typically because RBE
	// evicted a blob whose presence we'd memoized), try once to re-upload from
	// the local CAS and retry. Anything we can't recover ourselves bubbles up.
	ar, err := e.executeAndWait(ctx, action.ActionDigest.ToProto(), opts.SkipCacheLookup)
	var mbErr *upstreamMissingBlobsError
	if errors.As(err, &mbErr) {
		ar, err = e.recoverMissingAndRetry(ctx, action, mbErr, opts.SkipCacheLookup)
	}
	if err != nil {
		return nil, err
	}

	// Phase 3: pull every blob the result references into the local CAS so
	// future calls can hit the local action cache without the upstream.
	if err := e.downloadOutputs(ctx, ar); err != nil {
		return nil, fmt.Errorf("download outputs: %w", err)
	}
	return ar, nil
}

// uploadClaimed runs FindMissingBlobs over every digest the caller owns
// (newBlobs), uploads the ones the upstream reports as missing, and settles
// the corresponding uploadOps. Digests that turn out to be already-present
// upstream are settled with err=nil so waiters in other goroutines can
// proceed without paying for an upload.
//
// On any RPC failure, every still-unsettled entry in newBlobs is settled
// with the propagated error inside the calling Execute's defer (so waiters
// see the error rather than blocking forever).
func (e *Executor) uploadClaimed(ctx context.Context, newBlobs map[digest.Digest]*uploadOp) error {
	if len(newBlobs) == 0 {
		return nil
	}
	toCheck := make([]digest.Digest, 0, len(newBlobs))
	for d := range newBlobs {
		toCheck = append(toCheck, d)
	}
	missing, err := e.findMissing(ctx, toCheck)
	if err != nil {
		return fmt.Errorf("find missing inputs: %w", err)
	}
	missingSet := make(map[digest.Digest]struct{}, len(missing))
	for _, d := range missing {
		missingSet[d] = struct{}{}
	}
	// Settle the digests we just confirmed present upstream — no upload
	// needed, but waiters in other goroutines should unblock with success.
	for d, uop := range newBlobs {
		if _, m := missingSet[d]; !m {
			e.settleClaim(d, uop, nil)
			delete(newBlobs, d)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slog.Info("upstreamexec: uploading missing inputs",
		"count", len(missing), "claimed", len(toCheck))
	if err := e.upload(ctx, missing); err != nil {
		return fmt.Errorf("upload missing inputs: %w", err)
	}
	for _, d := range missing {
		if uop, ok := newBlobs[d]; ok {
			e.settleClaim(d, uop, nil)
			delete(newBlobs, d)
		}
	}
	return nil
}

// executeAndWait submits an Execute request and drains the operation stream
// until the final Done operation arrives, then unwraps the ExecuteResponse.
//
// This is the *upstream-facing* side of the proxy: if the gRPC stream to the
// upstream RBE breaks mid-action, we currently surface the error and let
// our caller retry the whole Execute. We do not implement WaitExecution
// against the upstream to recover the in-flight operation. (Kajiya's own
// service does implement WaitExecution for *its* clients — see
// execution.Service.WaitExecution. The two concerns are independent.)
func (e *Executor) executeAndWait(ctx context.Context, actionDigest *repb.Digest, skipCacheLookup bool) (*repb.ActionResult, error) {
	// Wrap ctx with a cancel so we can tear the stream down deterministically
	// after the result is in hand. drainStream uses this to preempt the
	// drain goroutine on timeout if the server misbehaves.
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := e.execClient.Execute(streamCtx, &repb.ExecuteRequest{
		InstanceName:    e.instanceName,
		ActionDigest:    actionDigest,
		SkipCacheLookup: skipCacheLookup,
	})
	if err != nil {
		return nil, fmt.Errorf("Execute: %w", err)
	}

	for {
		op, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("Execute stream ended without a Done operation")
		}
		if err != nil {
			return nil, fmt.Errorf("Execute recv: %w", err)
		}
		if !op.GetDone() {
			// Optional progress logging. ExecuteOperationMetadata.Stage tells
			// us QUEUED/EXECUTING/COMPLETED but we don't need to act on it.
			continue
		}
		// Drain the stream before unmarshalling so grpc observes the server's
		// trailing metadata + EOF and reports a clean close rather than
		// Canceled when our defer cancel() fires. No further operations are
		// expected after op.Done; any extra message is a protocol violation,
		// so we warn rather than error — the valid final op is already in hand.
		extra := 0
		clean := drainStream(defaultStreamDrainTimeout, cancel, func() {
			for {
				if _, err := stream.Recv(); err != nil {
					return
				}
				extra++
			}
		})
		if !clean {
			slog.Warn("upstreamexec: stream drain after Execute Done timed out",
				"name", op.GetName(), "timeout", defaultStreamDrainTimeout)
		}
		if extra > 0 {
			slog.Warn("upstreamexec: server sent extra operations after Done",
				"name", op.GetName(), "extra", extra)
		}
		return unwrapExecuteResponse(op)
	}
}

// unwrapExecuteResponse extracts the ExecuteResponse from a Done Operation,
// rejecting failures the same way a REAPI client would.
func unwrapExecuteResponse(op *longrunningpb.Operation) (*repb.ActionResult, error) {
	if errStatus := op.GetError(); errStatus != nil {
		return nil, fmt.Errorf("upstream Execute failed: code=%s message=%s",
			codes.Code(errStatus.Code), errStatus.Message)
	}
	respAny := op.GetResponse()
	if respAny == nil {
		return nil, fmt.Errorf("upstream Execute Done operation had no response")
	}
	var resp repb.ExecuteResponse
	if err := proto.Unmarshal(respAny.Value, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal ExecuteResponse: %w", err)
	}
	if resp.Status != nil && codes.Code(resp.Status.Code) != codes.OK {
		// An action that ran but exited non-zero is *not* an error here — we
		// pass it through as a successful ExecuteResponse with non-zero
		// ExitCode in the ActionResult. Only ExecuteResponse.status carries
		// upstream-level failures (e.g. couldn't fetch container, infra
		// errors). Pull out the well-known FAILED_PRECONDITION/MISSING shape
		// so Execute can recover it locally; everything else bubbles as a
		// generic upstream error (NOT a *blobstore.MissingBlobsError, which
		// would be misinterpreted as our local CAS being missing blobs).
		if mb := parseMissingBlobsStatus(resp.Status); mb != nil {
			return nil, mb
		}
		return nil, status.Errorf(codes.Code(resp.Status.Code),
			"upstream Execute failed: %s", resp.Status.Message)
	}
	if resp.Result == nil {
		return nil, fmt.Errorf("upstream ExecuteResponse missing Result")
	}
	return resp.Result, nil
}

// upstreamMissingBlobsError is returned when the upstream rejected Execute
// because it doesn't have one or more referenced blobs. Distinct from
// blobstore.MissingBlobsError on purpose: that one signals the *local* CAS
// is missing blobs and is translated into FAILED_PRECONDITION on the wire
// to our caller; this one is internal-only and triggers re-upload from our
// local CAS instead of being propagated as-is.
type upstreamMissingBlobsError struct {
	blobs []digest.Digest
	msg   string
}

func (e *upstreamMissingBlobsError) Error() string {
	return fmt.Sprintf("upstream missing %d blob(s): %s", len(e.blobs), e.msg)
}

// parseMissingBlobsStatus extracts digests from a FAILED_PRECONDITION
// status whose details carry one or more PreconditionFailure entries with
// MISSING violations. REAPI servers signal "I don't have these blobs" via
// google.rpc.PreconditionFailure with Type="MISSING" and Subject in the
// form "blobs/{hash}/{size}" (REAPI spec, Errors section). Returns nil if
// the status doesn't match this shape.
func parseMissingBlobsStatus(s *rpcstatuspb.Status) *upstreamMissingBlobsError {
	if codes.Code(s.GetCode()) != codes.FailedPrecondition {
		return nil
	}
	var blobs []digest.Digest
	for _, det := range s.GetDetails() {
		var pf errdetailpb.PreconditionFailure
		if err := det.UnmarshalTo(&pf); err != nil {
			continue
		}
		for _, v := range pf.GetViolations() {
			if v.GetType() != "MISSING" {
				continue
			}
			d, ok := parseBlobSubject(v.GetSubject())
			if !ok {
				continue
			}
			blobs = append(blobs, d)
		}
	}
	if len(blobs) == 0 {
		return nil
	}
	return &upstreamMissingBlobsError{blobs: blobs, msg: s.GetMessage()}
}

// parseBlobSubject parses a "blobs/{hash}/{size}" PreconditionFailure
// Subject into a digest. Returns ok=false if the format doesn't match.
func parseBlobSubject(subject string) (digest.Digest, bool) {
	parts := strings.SplitN(subject, "/", 3)
	if len(parts) != 3 || parts[0] != "blobs" {
		return digest.Empty, false
	}
	size, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return digest.Empty, false
	}
	d, err := digest.New(parts[1], size)
	if err != nil {
		return digest.Empty, false
	}
	return d, true
}

// recoverMissingAndRetry re-uploads any blobs the upstream complained about
// (provided we still have them locally) and retries Execute once. If we
// don't have a missing blob locally, we can't recover and the original
// missing-blobs condition is returned as a generic error — which is the
// honest answer: our local CAS doesn't carry the bytes either, so neither
// retry nor passthrough would help.
//
// The re-upload goes through the same claim/settle dedup as Execute phase 1,
// so concurrent Execute calls hitting the same eviction coalesce on a single
// upload rather than each re-uploading independently.
func (e *Executor) recoverMissingAndRetry(ctx context.Context, action *model.Action, mbErr *upstreamMissingBlobsError, skipCacheLookup bool) (*repb.ActionResult, error) {
	var canRecover, stillMissing []digest.Digest
	for _, d := range mbErr.blobs {
		if e.cas.Has(d) {
			canRecover = append(canRecover, d)
		} else {
			stillMissing = append(stillMissing, d)
		}
	}
	if len(stillMissing) > 0 {
		return nil, fmt.Errorf("upstream Execute missing %d blob(s) we don't have locally either: %v",
			len(stillMissing), stillMissing)
	}
	slog.Warn("upstreamexec: re-uploading blobs the upstream evicted",
		"count", len(canRecover), "action", action.ActionDigest)
	// Invalidate the cache entries first. After Delete, claimDigests below
	// will install fresh uploadOps; if a concurrent Execute also hits the
	// same eviction, only one of us will win the LoadOrStore race per
	// digest and the others will wait on the winner's uploadOp.
	for _, d := range canRecover {
		e.knownPresent.Delete(d)
	}
	newBlobs, pendingBlobs := e.claimDigests(canRecover)
	defer e.settleAll(newBlobs, errUploadAborted)

	// We already know these are missing upstream — the upstream just told
	// us. Skip FindMissingBlobs and go straight to upload.
	if len(newBlobs) > 0 {
		toUpload := make([]digest.Digest, 0, len(newBlobs))
		for d := range newBlobs {
			toUpload = append(toUpload, d)
		}
		if err := e.upload(ctx, toUpload); err != nil {
			return nil, fmt.Errorf("re-upload after upstream missing-blobs: %w", err)
		}
		for _, d := range toUpload {
			e.settleClaim(d, newBlobs[d], nil)
			delete(newBlobs, d)
		}
	}
	if err := waitPending(ctx, pendingBlobs); err != nil {
		return nil, err
	}
	return e.executeAndWait(ctx, action.ActionDigest.ToProto(), skipCacheLookup)
}
