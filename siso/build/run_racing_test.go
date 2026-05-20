// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/reapi/digest"
)

func TestIsContextCanceledErr(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil",
			err:  nil,
			want: false,
		},
		{
			name: "context.Canceled",
			err:  context.Canceled,
			want: true,
		},
		{
			name: "wrapped context.Canceled",
			err:  fmt.Errorf("something: %w", context.Canceled),
			want: true,
		},
		{
			name: "grpc Canceled status",
			err:  status.Error(codes.Canceled, "context canceled"),
			want: true,
		},
		{
			name: "wrapped grpc Canceled status",
			err:  fmt.Errorf("find missing: %w", status.Error(codes.Canceled, "context canceled")),
			want: true,
		},
		{
			name: "deeply wrapped grpc Canceled (CAS upload path)",
			err: fmt.Errorf("failed to upload all foo: %w",
				fmt.Errorf("wait for digest=abc/123: %w",
					fmt.Errorf("find missing: %w",
						status.Error(codes.Canceled, "context canceled")))),
			want: true,
		},
		{
			name: "grpc DeadlineExceeded status",
			err:  status.Error(codes.DeadlineExceeded, "deadline exceeded"),
			want: false,
		},
		{
			name: "grpc Unavailable status",
			err:  status.Error(codes.Unavailable, "unavailable"),
			want: false,
		},
		{
			name: "unrelated error",
			err:  fmt.Errorf("something went wrong"),
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, want := isContextCanceledErr(tt.err), tt.want; got != want {
				t.Errorf("isContextCanceledErr(%v) = %v, want %v", tt.err, got, want)
			}
		})
	}
}

func TestCoordinateRace(t *testing.T) {
	someErr := errors.New("some error")

	tests := []struct {
		name               string
		strictRemote       bool
		maxFallbackAllowed int64
		initialFallbacks   int64
		simulateRace       func(ch chan raceResult)
		wantWinnerType     raceResultType
		wantFallbackCount  int64
		wantFallbackCalled bool
		wantErr            error
	}{
		{
			name:               "RemoteSucceeded_CancelsLocal",
			strictRemote:       false,
			maxFallbackAllowed: 10,
			simulateRace: func(ch chan raceResult) {
				ch <- raceResult{resultType: raceRemote, err: nil}
				ch <- raceResult{resultType: raceCanceled, err: context.Canceled}
			},
			wantWinnerType:    raceRemote,
			wantFallbackCount: 0,
		},
		{
			name:               "LocalSucceeded_CancelsRemote",
			strictRemote:       false,
			maxFallbackAllowed: 10,
			simulateRace: func(ch chan raceResult) {
				ch <- raceResult{resultType: raceLocal, err: nil}
				ch <- raceResult{resultType: raceCanceled, err: context.Canceled}
			},
			wantWinnerType:    raceLocal,
			wantFallbackCount: 0,
		},
		{
			name:               "RemoteFailed_FallbackToLocal",
			strictRemote:       false,
			maxFallbackAllowed: 10,
			simulateRace: func(ch chan raceResult) {
				ch <- raceResult{resultType: raceRemote, err: someErr}
				ch <- raceResult{resultType: raceLocal, err: nil}
			},
			wantWinnerType:     raceLocal,
			wantFallbackCount:  1,
			wantFallbackCalled: true,
		},
		{
			name:               "RemoteFailed_StrictRemoteEnabled_NoFallback",
			strictRemote:       true,
			maxFallbackAllowed: 10,
			simulateRace: func(ch chan raceResult) {
				ch <- raceResult{resultType: raceRemote, err: someErr}
				ch <- raceResult{resultType: raceCanceled, err: context.Canceled}
			},
			wantWinnerType:     raceRemote,
			wantFallbackCount:  0,
			wantFallbackCalled: false,
		},
		{
			name:               "RemoteFailed_FallbackLimitExceeded",
			strictRemote:       false,
			maxFallbackAllowed: 1,
			initialFallbacks:   1,
			simulateRace: func(ch chan raceResult) {
				ch <- raceResult{resultType: raceRemote, err: someErr}
				ch <- raceResult{resultType: raceCanceled, err: context.Canceled}
			},
			wantFallbackCount:  2,
			wantFallbackCalled: false,
			wantErr:            someErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			ch := make(chan raceResult, 2)
			var canceled bool
			mockCancel := func() {
				canceled = true
				cancel()
			}

			var numFallback atomic.Int64
			numFallback.Store(tt.initialFallbacks)

			var fallbackCalled bool
			onFallback := func(err error) error {
				fallbackCalled = true
				return nil
			}

			// Run simulation in background
			go tt.simulateRace(ch)

			winner, err := coordinateRace(
				ctx,
				ch,
				mockCancel,
				tt.strictRemote,
				tt.maxFallbackAllowed,
				&numFallback,
				func() digest.Digest { return digest.Digest{} },
				onFallback,
			)

			if tt.wantErr != nil {
				if err == nil {
					t.Errorf("expected error containing %v, got nil", tt.wantErr)
				} else {
					var fallbackErr TooManyFallbackError
					if !errors.As(err, &fallbackErr) {
						t.Errorf("expected TooManyFallbackError, got %T: %v", err, err)
					} else if !errors.Is(fallbackErr.Err, tt.wantErr) {
						t.Errorf("expected wrapped error %v, got %v", tt.wantErr, fallbackErr.Err)
					}
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				if winner.resultType != tt.wantWinnerType {
					t.Errorf("winner type = %v; want %v", winner.resultType, tt.wantWinnerType)
				}
			}

			if numFallback.Load() != tt.wantFallbackCount {
				t.Errorf("fallbacks count = %d; want %d", numFallback.Load(), tt.wantFallbackCount)
			}

			if fallbackCalled != tt.wantFallbackCalled {
				t.Errorf("fallbackCalled = %t; want %t", fallbackCalled, tt.wantFallbackCalled)
			}

			// Verify cancellation behavior
			if tt.wantFallbackCalled && canceled {
				t.Errorf("should not cancel local on fallback, but cancel was called")
			}
			if !tt.wantFallbackCalled && tt.wantErr == nil && !canceled {
				t.Errorf("expected cancel to be called on the loser")
			}
		})
	}
}
