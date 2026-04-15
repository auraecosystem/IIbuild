// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package retry_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/reapi/retry"
)

func TestDo_NoRetry(t *testing.T) {
	ctx := t.Context()
	called := 0
	err := retry.Do(ctx, func() error {
		called++
		return nil
	})
	if err != nil {
		t.Errorf("retry.Do=%v; want nil", err)
	}
	if called != 1 {
		t.Errorf("called=%d; want 1", called)
	}
}

func TestDo_NonRetriableError(t *testing.T) {
	ctx := t.Context()
	called := 0
	testErr := fmt.Errorf("error")
	err := retry.Do(ctx, func() error {
		called++
		return testErr
	})
	if !errors.Is(err, testErr) {
		t.Errorf("retry.Do=%v; want testErr", err)
	}
	if called != 1 {
		t.Errorf("called=%d; want 1", called)
	}
}

func TestDo_RetriableError(t *testing.T) {
	ctx := t.Context()
	called := 0
	err := retry.Do(ctx, func() error {
		called++
		if called == 1 {
			return status.Error(codes.Internal, "retriable error")
		}
		return nil
	})
	if err != nil {
		t.Errorf("retry.Do=%v; want nil", err)
	}
	if called != 2 {
		t.Errorf("called=%d; want 2", called)
	}
}

func TestDo_DeadlineExceeded(t *testing.T) {
	ctx := t.Context()
	// DeadlineExceeded is not retriable by default.
	called := 0
	err := retry.Do(ctx, func() error {
		called++
		return status.Error(codes.DeadlineExceeded, "context deadline exceeded")
	})
	if got, want := status.Code(err), codes.DeadlineExceeded; got != want {
		t.Errorf("retry.Do code=%v; want %v", got, want)
	}
	if got, want := called, 1; got != want {
		t.Errorf("called=%d; want %d", got, want)
	}
}

func TestDo_WithRetriableCodesOnly_DeadlineExceeded(t *testing.T) {
	ctx := t.Context()
	// WithRetriableCodesOnly opts this call into retrying DeadlineExceeded.
	called := 0
	err := retry.Do(ctx, func() error {
		called++
		if called == 1 {
			return status.Error(codes.DeadlineExceeded, "context deadline exceeded")
		}
		return nil
	}, retry.WithRetriableCodesOnly(codes.DeadlineExceeded))
	if err != nil {
		t.Errorf("retry.Do=%v; want nil", err)
	}
	if got, want := called, 2; got != want {
		t.Errorf("called=%d; want %d", got, want)
	}
}

// TestDo_WithRetriableCodesOnly_ExcludesDefaults checks that the option
// replaces the default retriable set rather than extending it. A caller that
// only wants DeadlineExceeded must not stack a second retry loop on codes the
// gRPC method config already retries.
func TestDo_WithRetriableCodesOnly_ExcludesDefaults(t *testing.T) {
	for _, code := range []codes.Code{
		codes.Unavailable,
		codes.Internal,
		codes.ResourceExhausted,
		codes.Aborted,
		codes.Unknown,
		codes.Unauthenticated,
	} {
		t.Run(code.String(), func(t *testing.T) {
			called := 0
			err := retry.Do(t.Context(), func() error {
				called++
				return status.Error(code, "failed")
			}, retry.WithRetriableCodesOnly(codes.DeadlineExceeded))
			if got, want := status.Code(err), code; got != want {
				t.Errorf("retry.Do code=%v; want %v", got, want)
			}
			if got, want := called, 1; got != want {
				t.Errorf("called=%d; want %d", got, want)
			}
		})
	}
}

func TestDo_AuthError(t *testing.T) {
	ctx := t.Context()
	called := 0
	err := retry.Do(ctx, func() error {
		called++
		if called > 2 {
			return context.DeadlineExceeded
		}
		return status.Error(codes.PermissionDenied, "permission denied")
	})
	if code := status.Code(err); code != codes.PermissionDenied {
		t.Errorf("retry.Do=%v; want %v", err, codes.PermissionDenied)
	}
	if called != 2 {
		t.Errorf("called=%d; want 2", called)
	}
}

func TestDo_ResourceExhausted(t *testing.T) {
	ctx := t.Context()
	called := 0
	err := retry.Do(ctx, func() error {
		called++
		if called == 1 {
			return status.Error(codes.ResourceExhausted, "resource exhausted")
		}
		return nil
	})
	if err != nil {
		t.Errorf("retry.Do=%v; want nil", err)
	}
	if called != 2 {
		t.Errorf("called=%d; want 2", called)
	}
}
