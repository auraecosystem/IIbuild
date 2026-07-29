// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"context"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// DynamicMetricsNode represents a virtual file that generates metrics JSON on-demand.
type DynamicMetricsNode struct {
	v *VFS
	fs.Inode
	owner fuse.Owner
}

var _ = (fs.NodeGetattrer)((*DynamicMetricsNode)(nil))
var _ = (fs.NodeOpener)((*DynamicMetricsNode)(nil))

func (n *DynamicMetricsNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = syscall.S_IFREG | 0444 // Read-only
	out.Owner = n.v.owner

	if fh != nil {
		if reader, ok := fh.(*metricsReader); ok {
			out.Size = uint64(len(reader.content))
			return 0
		}
	}

	// Fallback if called without fh (e.g. during lookup/stat)
	data, _ := n.v.metrics.JSON()
	out.Size = uint64(len(data))
	return 0
}

// metricsReader acts as the FileHandle, storing a consistent snapshot of the metrics
// captured at the moment the file was opened.
type metricsReader struct {
	content []byte
}

var _ = (fs.FileReader)((*metricsReader)(nil))

func (n *DynamicMetricsNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 {
		return nil, 0, syscall.EROFS
	}

	// Capture snapshot of metrics at Open time
	data, err := n.v.metrics.JSON()
	if err != nil {
		return nil, 0, syscall.EIO
	}

	// Use FOPEN_DIRECT_IO to prevent the kernel from caching attributes/content,
	// ensuring subsequent opens get fresh metrics.
	return &metricsReader{content: data}, fuse.FOPEN_DIRECT_IO, 0
}

func (r *metricsReader) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if off >= int64(len(r.content)) {
		return fuse.ReadResultData(nil), 0
	}
	end := min(off+int64(len(dest)), int64(len(r.content)))
	return fuse.ReadResultData(r.content[off:end]), 0
}
