// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/reapi/digest"
)

type raceResultType int

const (
	raceRemote raceResultType = iota
	raceLocal
	raceCanceled
)

type raceResult struct {
	resultType raceResultType
	err        error
}

// runRacing runs a step with local and remote execution in parallel.
// Whichever finishes first wins; the loser is cancelled.
// If either side fails, the step fails immediately (no cross-fallback).
func (b *Builder) runRacing(ctx context.Context, step *Step) error {
	ctx, span := trace.NewSpan(ctx, "racing")
	defer span.Close(nil)

	step.metrics.Racing = true

	preprocErr := preprocCmd(ctx, b, step)
	if preprocErr != nil {
		// Can't determine inputs for remote — just run locally.
		clog.Infof(ctx, "racing: preproc failed, local only: %v", preprocErr)
		return b.execLocal(ctx, step)
	}
	dedupInputs(ctx, step.cmd)

	// Check remote cache with full deps.
	if b.cache != nil && b.reCacheEnableRead {
		err := b.execRemoteCache(ctx, step)
		if err == nil {
			return nil
		}
		clog.Infof(ctx, "racing: cache miss: %v", err)
	}

	if !b.reExecEnable {
		// Remote execution disabled — just run locally.
		return b.execLocal(ctx, step)
	}

	// Clone the step for the local racer so the two sides don't
	// interfere with each other's mutable state.
	localStep := step.Clone()

	// Skip RecordOutputs inside remoteExec.Run so that the remote
	// goroutine does not modify hashFS concurrently with the local
	// goroutine's RecordOutputsFromLocal.  Outputs are recorded
	// after the race is decided (see raceRemote case below).
	step.cmd.SkipRecordOutputs = true

	raceCtx, raceCancel := context.WithCancel(ctx)
	defer raceCancel()
	ch := make(chan raceResult, 2)

	// Remote goroutine — only the execution phase (no updateDeps/outputs).
	// Post-processing runs after the race is decided to avoid hashFS
	// races with the local goroutine's RecordOutputsFromLocal.
	go func() {
		// ctx is the build context; raceCtx is canceled when the
		// race decides. Use ctx for CAS uploads so they survive
		// race cancellation and don't poison shared upload
		// operations used by other steps (reclient-style).
		err := b.execRemoteRun(ctx, raceCtx, step)
		if isContextCanceledErr(err) {
			ch <- raceResult{resultType: raceCanceled, err: err}
			return
		}
		ch <- raceResult{resultType: raceRemote, err: err}
	}()

	// Local goroutine — full execLocal (including post-processing).
	go func() {
		err := b.execLocal(raceCtx, localStep)
		if isContextCanceledErr(err) {
			ch <- raceResult{resultType: raceCanceled, err: err}
			return
		}
		ch <- raceResult{resultType: raceLocal, err: err}
	}()

	winner, err := coordinateRace(ctx, ch, raceCancel, b.strictRemote, b.maxFallbackAllowed, &b.numFallback,
		func() digest.Digest { return step.cmd.ActionDigest() },
		func(remoteErr error) error {
			b.progressStepFallback(step)
			step.metrics.Fallback = true
			ar, _ := step.cmd.ActionResult()
			step.cmd.SetRemoteFallbackResult(ar, remoteErr)
			step.cmd.AuxiliaryOutputDigests = nil
			return nil
		},
	)
	if err != nil {
		return err
	}

	switch winner.resultType {
	case raceRemote:
		step.metrics.RacingWinner = "remote"
		clog.Infof(ctx, "racing: remote won")
		if winner.err != nil {
			return winner.err
		}
		// The loser (local) has been canceled and drained, but its
		// RecordOutputsFromLocal may have overwritten the remote's
		// CAS-backed hashFS entries.  Re-record the remote outputs
		// so that updateDeps and outputs see the correct state.
		if err := step.cmd.RecordOutputs(ctx, step.cmd.HashFS.DataSource(), time.Now()); err != nil {
			return err
		}
		if err := b.updateDeps(ctx, step); err != nil {
			return err
		}
		return b.outputs(ctx, step)

	case raceLocal:
		step.metrics.RacingWinner = "local"
		step.metrics.IsRemote = false
		step.metrics.IsLocal = true
		if step.metrics.Fallback {
			clog.Infof(ctx, "racing: local fallback finished")
		} else {
			clog.Infof(ctx, "racing: local won")
		}
		if winner.err != nil {
			return winner.err
		}
		// execLocal already called updateDeps, cacheWrite, and
		// checkLocalOutputs on localStep. Copy the results back.
		step.metrics.copyExecResult(&localStep.metrics)
		result, cached := localStep.cmd.ActionResult()
		step.cmd.SetActionResult(result, cached)
		// Local outputs are already on disk — no need to call
		// b.outputs(), b.updateDeps(), or b.checkLocalOutputs()
		// since execLocal already did all of that on localStep.
		return nil

	default:
		// Both were canceled — parent context was canceled.
		clog.Warningf(ctx, "racing: both sides canceled")
		return winner.err
	}
}

// isContextCanceledErr reports whether err wraps context.Canceled or
// a gRPC status with code Canceled.  gRPC wraps context.Canceled into
// a status error whose Is method does not match context.Canceled, so
// errors.Is alone is insufficient.  This also catches cancellation
// errors propagated through shared infrastructure (e.g. CAS upload
// ops) where a different goroutine's context was canceled.
func isContextCanceledErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	// Unwrap through fmt.Errorf %w chains to find a gRPC status error.
	var se interface{ GRPCStatus() *status.Status }
	if errors.As(err, &se) {
		return se.GRPCStatus().Code() == codes.Canceled
	}
	return false
}

func coordinateRace(
	ctx context.Context,
	ch <-chan raceResult,
	raceCancel context.CancelFunc,
	strictRemote bool,
	maxFallbackAllowed int64,
	numFallback *atomic.Int64,
	actionDigest func() digest.Digest,
	onFallback func(err error) error,
) (raceResult, error) {
	first := <-ch
	if first.resultType == raceCanceled {
		// First result was a cancellation (e.g. couldn't acquire
		// semaphore, or gRPC canceled from shared CAS upload).
		// Wait for the second result instead.
		winner := <-ch
		return winner, nil
	}

	if first.resultType == raceRemote && first.err != nil && !strictRemote {
		// Remote failed, and strict remote is NOT enabled.
		// Check if fallback is allowed.
		if n := numFallback.Add(1); n >= maxFallbackAllowed {
			clog.Warningf(ctx, "racing: remote failed but too many fallbacks: %v", first.err)
			raceCancel()
			<-ch
			return raceResult{}, fmt.Errorf("remote-exec %w", TooManyFallbackError{
				Action:    actionDigest(),
				Fallbacks: n,
				Limit:     maxFallbackAllowed,
				Err:       first.err,
			})
		}
		clog.Infof(ctx, "racing: remote failed: %v. fallback to local", first.err)
		if err := onFallback(first.err); err != nil {
			raceCancel()
			<-ch
			return raceResult{}, err
		}
		// Wait for local to finish.
		second := <-ch
		return second, nil
	}

	// Cancel the loser.
	raceCancel()
	// Wait for the second goroutine to finish before returning,
	// so we don't leak goroutines that hold semaphore slots.
	<-ch
	return first, nil
}
