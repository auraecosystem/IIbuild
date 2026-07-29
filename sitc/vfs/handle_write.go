// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// The write side of an open file handle. These operations only ever reach
// an upper-layer file descriptor.

package vfs

import (
	"context"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"golang.org/x/sys/unix"

	"go.chromium.org/build/sitc/internal/logf"
)

var _ = (fs.FileWriter)((*VirtualFileHandle)(nil))
var _ = (fs.FileFsyncer)((*VirtualFileHandle)(nil))
var _ = (fs.FileAllocater)((*VirtualFileHandle)(nil))

func (fh *VirtualFileHandle) Write(ctx context.Context, data []byte, off int64) (uint32, syscall.Errno) {
	t0 := time.Now()
	var bytesWritten int
	defer func() { fh.v.metrics.Record("write", time.Since(t0), int64(bytesWritten)) }()

	fd, err := fh.StartOp()
	if err != nil {
		return 0, toErrno(err)
	}
	defer fh.EndOp()

	n, serr := syscall.Pwrite(fd, data, off)
	if serr != nil {
		return 0, toErrno(serr)
	}
	bytesWritten = n
	if fh.node != nil && n > 0 {
		newSize := uint64(off + int64(n))
		fh.node.mu.Lock()
		if newSize > fh.node.attr.Size {
			fh.node.attr.Size = newSize
			fh.node.sizeBytes = int64(newSize)
		}
		fh.node.contentChangedLocked()
		fh.node.mu.Unlock()
	}
	return uint32(n), 0
}

func (fh *VirtualFileHandle) Fsync(ctx context.Context, flags uint32) syscall.Errno {
	fd, err := fh.StartOp()
	if err != nil {
		return toErrno(err)
	}
	defer fh.EndOp()

	serr := syscall.Fsync(fd)
	if serr != nil {
		logf.Warnf("FUSE: Fsync syscall failed on fd %d: %v", fd, serr)
		return toErrno(serr)
	}
	return 0
}

func (fh *VirtualFileHandle) Allocate(ctx context.Context, off uint64, size uint64, mode uint32) syscall.Errno {
	fd, err := fh.StartOp()
	if err != nil {
		return toErrno(err)
	}
	defer fh.EndOp()

	serr := syscall.Fallocate(fd, mode, int64(off), int64(size))
	if serr != nil {
		logf.Warnf("FUSE: Fallocate syscall failed on fd %d (off: %d, size: %d, mode: %d): %v", fd, off, size, mode, serr)
		return toErrno(serr)
	}
	if fh.node != nil {
		fh.node.mu.Lock()
		// Extension grows the file unless KEEP_SIZE is set.
		if mode&unix.FALLOC_FL_KEEP_SIZE == 0 {
			if newSize := off + size; newSize > fh.node.attr.Size {
				fh.node.attr.Size = newSize
				fh.node.sizeBytes = int64(newSize)
			}
		}
		// Extension, hole punching and zero range all change the bytes:
		// the cached digest is stale.
		fh.node.contentChangedLocked()
		fh.node.mu.Unlock()
	}
	return 0
}
