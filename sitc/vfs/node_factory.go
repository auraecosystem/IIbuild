// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"context"
	"os"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/hashigo/digest"
)

// attrNow returns attributes for a freshly created virtual node, stamped
// with the current time.
func (v *VFS) attrNow(mode uint32, size uint64, nlink uint32) fuse.Attr {
	now := time.Now()
	return fuse.Attr{
		Mode:      mode,
		Size:      size,
		Owner:     v.owner,
		Mtime:     uint64(now.Unix()),
		Mtimensec: uint32(now.Nanosecond()),
		Ctime:     uint64(now.Unix()),
		Ctimensec: uint32(now.Nanosecond()),
		Nlink:     nlink,
	}
}

// attrFromInfo returns attributes mirroring a physical file or directory.
// typ is the S_IFMT type bit to combine with the permission bits.
func (v *VFS) attrFromInfo(info os.FileInfo, typ uint32, nlink uint32) fuse.Attr {
	mt := info.ModTime()
	a := fuse.Attr{
		Mode:      uint32(info.Mode().Perm()) | typ,
		Owner:     v.owner,
		Mtime:     uint64(mt.Unix()),
		Mtimensec: uint32(mt.Nanosecond()),
		Ctime:     uint64(mt.Unix()),
		Ctimensec: uint32(mt.Nanosecond()),
		Nlink:     nlink,
	}
	if typ == syscall.S_IFREG {
		a.Size = uint64(info.Size())
	}
	return a
}

// statNlink returns the physical link count, or def if unavailable.
func statNlink(info os.FileInfo, def uint32) uint32 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint32(stat.Nlink)
	}
	return def
}

func (v *VFS) newDirNode(relPath string, attr fuse.Attr, dg digest.Digest) *VirtualDir {
	return &VirtualDir{v: v, attr: attr, digest: dg, relPath: relPath}
}

// newFileNode creates a file node. casBacked must be true only when the
// content is served from the shared CAS (a remote tree child or a registered
// output); a file whose bytes live in the upper or lower layer is not
// CAS-backed even if a digest is known for it.
func (v *VFS) newFileNode(relPath string, attr fuse.Attr, digestHash string, size int64, casBacked bool) *VirtualFileNode {
	return &VirtualFileNode{v: v, attr: attr, digest: digestHash, casBacked: casBacked, sizeBytes: size, relPath: relPath}
}

func (v *VFS) newSymlinkNode(target string) *VirtualSymlinkNode {
	return &VirtualSymlinkNode{v: v, target: target, owner: v.owner}
}

// addChildLocked creates the inode for a freshly constructed node and binds
// it under d. Must be called with treeMu held.
func (d *VirtualDir) addChildLocked(ctx context.Context, name string, ops fs.InodeEmbedder, ifmt uint32) *fs.Inode {
	inode := d.NewPersistentInode(ctx, ops, fs.StableAttr{Mode: ifmt})
	d.AddChild(name, inode, true)
	return inode
}

// addChild takes the tree lock and binds the node under d. If a child
// already exists at name (typically from a concurrent registration), that
// child is returned unchanged with added=false instead of being
// overwritten.
func (d *VirtualDir) addChild(ctx context.Context, name string, ops fs.InodeEmbedder, ifmt uint32) (*fs.Inode, bool) {
	d.v.treeMu.Lock()
	defer d.v.treeMu.Unlock()
	if existing := d.GetChild(name); existing != nil {
		return existing, false
	}
	return d.addChildLocked(ctx, name, ops, ifmt), true
}
