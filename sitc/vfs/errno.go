// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"errors"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type grpcStatus interface {
	GRPCStatus() *status.Status
}

func toErrno(err error) syscall.Errno {
	if err == nil {
		return 0
	}

	// Check if it is a gRPC status error, unwrapping if necessary.
	var gs grpcStatus
	if errors.As(err, &gs) {
		st := gs.GRPCStatus()
		switch st.Code() {
		case codes.OK:
			return 0
		case codes.Canceled:
			return syscall.ECANCELED
		case codes.Unknown:
			return syscall.EIO
		case codes.InvalidArgument:
			return syscall.EINVAL
		case codes.DeadlineExceeded:
			return syscall.ETIMEDOUT
		case codes.NotFound:
			return syscall.ENOENT
		case codes.AlreadyExists:
			return syscall.EEXIST
		case codes.PermissionDenied:
			return syscall.EACCES
		case codes.ResourceExhausted:
			return syscall.ENOSPC
		case codes.FailedPrecondition:
			return syscall.EINVAL
		case codes.Aborted:
			return syscall.ECONNABORTED
		case codes.OutOfRange:
			return syscall.EDOM
		case codes.Unimplemented:
			return syscall.ENOTSUP
		case codes.Internal:
			return syscall.EIO
		case codes.Unavailable:
			return syscall.EAGAIN
		case codes.DataLoss:
			return syscall.EIO
		case codes.Unauthenticated:
			return syscall.EACCES
		default:
			return syscall.EIO
		}
	}

	// Fallback to standard go-fuse ToErrno
	return fs.ToErrno(err)
}
