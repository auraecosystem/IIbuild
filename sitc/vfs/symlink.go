// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"context"
	"sync"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/sitc/internal/logf"
)

// VirtualSymlinkNode represents a virtual symlink node. It keeps its own
// owner because Setattr emulates chown in memory.
type VirtualSymlinkNode struct {
	fs.Inode
	v      *VFS
	mu     sync.Mutex
	target string
	owner  fuse.Owner // protected by mu; Setattr emulates chown in memory
}

var _ = (fs.NodeReadlinker)((*VirtualSymlinkNode)(nil))
var _ = (fs.NodeGetattrer)((*VirtualSymlinkNode)(nil))
var _ = (fs.NodeSetattrer)((*VirtualSymlinkNode)(nil))

func (s *VirtualSymlinkNode) Readlink(ctx context.Context) ([]byte, syscall.Errno) {
	return []byte(s.target), 0
}

func (s *VirtualSymlinkNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	s.mu.Lock()
	defer s.mu.Unlock()
	out.Mode = syscall.S_IFLNK | 0777
	out.Owner = s.owner
	out.Size = uint64(len(s.target))
	out.Nlink = 1
	return 0
}

func (s *VirtualSymlinkNode) Setattr(ctx context.Context, fh fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	s.mu.Lock()
	defer s.mu.Unlock()

	if in.Valid&(fuse.FATTR_UID|fuse.FATTR_GID) != 0 {
		if in.Valid&fuse.FATTR_UID != 0 {
			s.owner.Uid = in.Uid
		}
		if in.Valid&fuse.FATTR_GID != 0 {
			s.owner.Gid = in.Gid
		}
		logf.Debugf("FUSE: Successfully updated in-memory owner for symlink to UID:%d GID:%d", s.owner.Uid, s.owner.Gid)
	}

	out.Mode = syscall.S_IFLNK | 0777
	out.Owner = s.owner
	out.Size = uint64(len(s.target))
	out.Nlink = 1
	return 0
}
