// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/execute"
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

func TestRemoteClaimFallbackIfAllowed(t *testing.T) {
	tests := []struct {
		name               string
		err                error
		maxFallbackAllowed int64
		initialFallbacks   int64
		failuresAllowed    int
		cmdStdout          string
		wantOk             bool
		wantErr            error
	}{
		{
			name:               "ContextCanceled",
			err:                context.Canceled,
			maxFallbackAllowed: 10,
			wantOk:             false,
			wantErr:            context.Canceled,
		},
		{
			name:               "DeadlineExceeded",
			err:                context.DeadlineExceeded,
			maxFallbackAllowed: 10,
			wantOk:             true,
		},
		{
			name:               "ErrNotRelocatable",
			err:                errNotRelocatable,
			maxFallbackAllowed: 10,
			wantOk:             false,
			wantErr:            errNotRelocatable,
		},
		{
			name:               "ErrNotInsideWorkspace",
			err:                errNotInsideWorkspace,
			maxFallbackAllowed: 10,
			wantOk:             false,
			wantErr:            errNotInsideWorkspace,
		},
		{
			name:               "ExitError_DefaultAllowFallback",
			err:                execute.ExitError{ExitCode: 1},
			maxFallbackAllowed: 10,
			wantOk:             true,
		},
		{
			name:               "ExitError_PreferNoFallback",
			err:                execute.ExitError{ExitCode: 1},
			maxFallbackAllowed: 10,
			failuresAllowed:    1,
			cmdStdout:          "compile error",
			wantOk:             false,
			wantErr:            execute.ExitError{ExitCode: 1},
		},
		{
			name:               "ExitError_SIGKILL_AlwaysFallback",
			err:                execute.ExitError{ExitCode: 137},
			maxFallbackAllowed: 10,
			failuresAllowed:    1,
			cmdStdout:          "oom",
			wantOk:             true,
		},
		{
			name:               "FallbackLimitExceeded",
			err:                status.Error(codes.Unavailable, "unavailable"),
			maxFallbackAllowed: 1,
			initialFallbacks:   1,
			wantOk:             false,
			wantErr:            status.Error(codes.Unavailable, "unavailable"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			b := &Builder{
				maxFallbackAllowed: tt.maxFallbackAllowed,
			}
			b.numFallback.Store(tt.initialFallbacks)
			b.failures.allowed = tt.failuresAllowed
			if b.failures.allowed == 0 {
				b.failures.allowed = 2
			}

			cmd := &execute.Cmd{
				Args: []string{"clang++", "foo.cc"},
			}
			cmd.SetActionDigest(digest.Digest{Hash: "dummy", SizeBytes: 100})
			if tt.cmdStdout != "" {
				_, _ = cmd.StdoutWriter().Write([]byte(tt.cmdStdout))
			}

			step := &Step{
				outputPaths: []string{"foo.o"},
				cmd:         cmd,
				def:         fakeStepDef{},
			}

			ok, err := b.remoteClaimFallbackIfAllowed(ctx, step, tt.err)

			if ok != tt.wantOk {
				t.Errorf("remoteClaimFallbackIfAllowed() ok = %t; want %t", ok, tt.wantOk)
			}

			if tt.wantErr != nil {
				if err == nil {
					t.Errorf("expected error containing %v, got nil", tt.wantErr)
				} else {
					if tt.name == "FallbackLimitExceeded" {
						var fallbackErr TooManyFallbackError
						if !errors.As(err, &fallbackErr) {
							t.Errorf("expected TooManyFallbackError, got %T: %v", err, err)
						} else if !errors.Is(fallbackErr.Err, tt.wantErr) {
							t.Errorf("expected wrapped error %v, got %v", tt.wantErr, fallbackErr.Err)
						}
					} else {
						if !errors.Is(err, tt.wantErr) && !errors.Is(errors.Unwrap(err), tt.wantErr) {
							t.Errorf("expected error %v, got %v", tt.wantErr, err)
						}
					}
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
			}
		})
	}
}
