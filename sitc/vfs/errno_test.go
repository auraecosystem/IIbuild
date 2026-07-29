// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"fmt"
	"os"
	"syscall"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestToErrno(t *testing.T) {
	// Test standard OS error
	osErr := os.ErrNotExist
	if errno := toErrno(osErr); errno != syscall.ENOENT {
		t.Errorf("Expected toErrno(os.ErrNotExist) = ENOENT, got %v", errno)
	}

	// Test gRPC status error (raw)
	grpcErr := status.Error(codes.PermissionDenied, "permission denied")
	if errno := toErrno(grpcErr); errno != syscall.EACCES {
		t.Errorf("Expected toErrno(PermissionDenied) = EACCES, got %v", errno)
	}

	// Test wrapped gRPC status error
	wrappedErr := fmt.Errorf("failed to fetch: %w", grpcErr)
	if errno := toErrno(wrappedErr); errno != syscall.EACCES {
		t.Errorf("Expected toErrno(wrapped PermissionDenied) = EACCES, got %v", errno)
	}

	// Test NotFound mapping
	notFoundErr := status.Error(codes.NotFound, "not found")
	if errno := toErrno(notFoundErr); errno != syscall.ENOENT {
		t.Errorf("Expected toErrno(NotFound) = ENOENT, got %v", errno)
	}

	// Test nil
	if errno := toErrno(nil); errno != 0 {
		t.Errorf("Expected toErrno(nil) = 0, got %v", errno)
	}
}
