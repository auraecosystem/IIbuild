// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"context"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// InMemoryFileNode represents a virtual file with in-memory content.
type InMemoryFileNode struct {
	fs.Inode
	content []byte
	owner   fuse.Owner
	mtime   time.Time
}

var _ = (fs.NodeGetattrer)((*InMemoryFileNode)(nil))
var _ = (fs.NodeOpener)((*InMemoryFileNode)(nil))
var _ = (fs.NodeReader)((*InMemoryFileNode)(nil))

func (n *InMemoryFileNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = syscall.S_IFREG | 0444 // Read-only
	out.Size = uint64(len(n.content))
	out.Owner = n.owner
	out.Mtime = uint64(n.mtime.Unix())
	out.Mtimensec = uint32(n.mtime.Nanosecond())
	return 0
}

func (n *InMemoryFileNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	// Only allow read opens
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 {
		return nil, 0, syscall.EROFS
	}
	return nil, fuse.FOPEN_KEEP_CACHE, 0
}

func (n *InMemoryFileNode) Read(ctx context.Context, f fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if off >= int64(len(n.content)) {
		return fuse.ReadResultData(nil), 0
	}
	end := min(off+int64(len(dest)), int64(len(n.content)))
	return fuse.ReadResultData(n.content[off:end]), 0
}
