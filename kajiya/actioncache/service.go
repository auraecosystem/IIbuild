// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package actioncache implements the REAPI ActionCache service.
package actioncache

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/server"
)

// Service implements the REAPI ActionCache service.
type Service struct {
	repb.UnimplementedActionCacheServer

	// The ActionCache to use for storing ActionResults.
	ac *ActionCache

	// The blobstore.ContentAddressableStorage to use for reading blobs.
	cas *blobstore.ContentAddressableStorage

	// vp is non-nil only when --simulate_empty_cas is set. When non-nil, a
	// successful GetActionResult marks every blob the cached ActionResult
	// references as virtually present so the client can subsequently fetch
	// them via BatchReadBlobs / Read.
	vp *blobstore.VirtualPresence

	// hideHits is true when --simulate_action_cache_misses is set:
	// GetActionResult returns NotFound regardless of disk state, so clients
	// exercise their full cache-miss execute-request build path. The
	// execution service still consults the real on-disk cache internally
	// when Execute fires, so the action returns as a (cached) result and
	// doesn't actually run.
	hideHits bool
}

// Register creates and registers a new Service with the given gRPC server.
// vp may be nil; pass a non-nil VirtualPresence to enable
// --simulate_empty_cas behaviour for the action cache RPCs. hideHits=true
// makes GetActionResult always return NotFound.
func Register(s *grpc.Server, ac *ActionCache, cas *blobstore.ContentAddressableStorage, vp *blobstore.VirtualPresence, hideHits bool) error {
	if ac == nil {
		return fmt.Errorf("ac must be set")
	}

	if cas == nil {
		return fmt.Errorf("cas must be set")
	}

	service := &Service{
		ac:       ac,
		cas:      cas,
		vp:       vp,
		hideHits: hideHits,
	}
	repb.RegisterActionCacheServer(s, service)
	return nil
}

// GetActionResult returns the ActionResult for a given action digest.
func (s *Service) GetActionResult(ctx context.Context, request *repb.GetActionResultRequest) (resp *repb.ActionResult, err error) {
	defer func() {
		if err != nil {
			if status.Code(err) == codes.NotFound {
				slog.Warn("GetActionResult", "action", request.ActionDigest, "result", "cache miss")
			} else {
				slog.Error("GetActionResult", "action", request.ActionDigest, "error", err)
			}
		} else {
			slog.Info("GetActionResult", "action", request.ActionDigest, "result", "cache hit")
		}
	}()

	// If the client explicitly specifies a DigestFunction, ensure that it's SHA256.
	if request.DigestFunction != repb.DigestFunction_UNKNOWN && request.DigestFunction != repb.DigestFunction_SHA256 {
		return nil, status.Errorf(codes.InvalidArgument, "hash function %q is not supported", request.DigestFunction.String())
	}

	actionDigest, err := digest.NewFromProto(request.ActionDigest)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	// In --simulate_action_cache_misses mode, force every GetActionResult to
	// look like a miss so the client builds and sends a full Execute request.
	// The execution service's internal cache check still consults the real
	// on-disk cache, so the action returns as a (cached) result without
	// actually running.
	if s.hideHits {
		return nil, status.Errorf(codes.NotFound, "action digest %s not found in cache", actionDigest)
	}

	actionResult, err := s.ac.Get(actionDigest)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, status.Errorf(codes.NotFound, "action digest %s not found in cache", actionDigest)
		}
		return nil, status.Error(codes.Internal, err.Error())
	}

	// In simulate-empty-CAS mode the client believes nothing is in the CAS
	// until the action "produces" it. A cache hit here is exactly that
	// production event for the result's referenced blobs (output files,
	// stdout/stderr, output directories) — mark them virtually present so
	// the client's follow-up BatchReadBlobs / Read calls succeed.
	if s.vp != nil {
		if blobs, berr := s.ac.ReferencedBlobs(actionResult); berr == nil {
			s.vp.MarkPresent(server.InvocationID(ctx), blobs...)
		}
	}

	return actionResult, nil
}

// UpdateActionResult stores an ActionResult for a given action digest on disk.
func (s *Service) UpdateActionResult(ctx context.Context, request *repb.UpdateActionResultRequest) (resp *repb.ActionResult, err error) {
	defer func() {
		if err != nil {
			slog.Error("UpdateActionResult", "action", request.ActionDigest, "error", err)
		} else {
			slog.Info("UpdateActionResult", "action", request.ActionDigest)
		}
	}()

	// If the client explicitly specifies a DigestFunction, ensure that it's SHA256.
	if request.DigestFunction != repb.DigestFunction_UNKNOWN && request.DigestFunction != repb.DigestFunction_SHA256 {
		return nil, status.Errorf(codes.InvalidArgument, "hash function %q is not supported", request.DigestFunction.String())
	}

	// Check that the client didn't send inline stdout / stderr data.
	if request.ActionResult.StdoutRaw != nil {
		return nil, status.Error(codes.InvalidArgument, "client should not populate stdout_raw during upload")
	}
	if request.ActionResult.StderrRaw != nil {
		return nil, status.Error(codes.InvalidArgument, "client should not populate stderr_raw during upload")
	}

	// Check that the action digest is valid.
	actionDigest, err := digest.NewFromProto(request.ActionDigest)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	// Check that the action is present in our CAS.
	if !s.cas.Has(actionDigest) {
		return nil, status.Errorf(codes.NotFound, "action digest %s not found in CAS", actionDigest)
	}

	// Refuse to install a cache entry that references blobs the client
	// hasn't uploaded — otherwise a future GetActionResult would hand the
	// client digests it can't fetch.
	if _, err := s.ac.ReferencedBlobs(request.ActionResult); err != nil {
		var mbe *blobstore.MissingBlobsError
		if errors.As(err, &mbe) {
			return nil, status.Errorf(codes.NotFound, "referenced blob %s not found in CAS", mbe.Blobs[0])
		}
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	// Store the action result.
	if err := s.ac.Put(actionDigest, request.ActionResult); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	// Return the action result.
	return request.ActionResult, nil
}
