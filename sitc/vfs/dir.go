// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/sitc/internal/logf"
)

type remoteChild struct {
	mode         uint32
	digest       digest.Digest // empty for symlinks
	target       string        // target for symlinks
	size         int64
	isExecutable bool
}

// VirtualDir represents a virtual directory node with RBE CAS support.
type VirtualDir struct {
	fs.Inode
	v *VFS
	// attrMu protects attr and relPath.
	attrMu  sync.Mutex
	attr    fuse.Attr
	relPath string

	// childMu serializes file injection into this directory while treeMu
	// is held shared. Holders of an exclusive treeMu are already globally
	// serialized. Leaf lock below treeMu.
	childMu sync.Mutex

	digest digest.Digest

	// Cached remote children metadata from CAS (populated lazily)
	mu             sync.Mutex
	remoteChildren map[string]remoteChild

	// Cached physical localLower entries (populated lazily)
	localLowerMu        sync.Mutex
	localLowerPopulated bool
	localLowerFiles     map[string]bool
}

var _ = (fs.NodeGetattrer)((*VirtualDir)(nil))
var _ = (fs.NodeLookuper)((*VirtualDir)(nil))
var _ = (fs.NodeOpendirer)((*VirtualDir)(nil))
var _ = (fs.NodeReaddirer)((*VirtualDir)(nil))

// path returns the directory's current path relative to the mount root.
func (d *VirtualDir) path() string {
	d.attrMu.Lock()
	defer d.attrMu.Unlock()
	return d.relPath
}

func (d *VirtualDir) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	t0 := time.Now()
	defer func() { d.v.metrics.Record("getattr", time.Since(t0), 0) }()
	d.attrMu.Lock()
	defer d.attrMu.Unlock()
	logf.Debugf("FUSE: Getattr called on directory: %q", d.relPath)
	if d.v.upperDir != "" {
		upperPath := filepath.Join(d.v.upperDir, d.relPath)
		if info, err := os.Stat(upperPath); err == nil {
			// A virtual child injection (touchCMtimeNow) may have bumped the
			// union-tree mtime past the physical directory's. Keep whichever
			// is newer so consumers can still observe the injection.
			phys := info.ModTime()
			cur := time.Unix(int64(d.attr.Mtime), int64(d.attr.Mtimensec))
			if phys.After(cur) {
				d.attr.Mtime = uint64(phys.Unix())
				d.attr.Mtimensec = uint32(phys.Nanosecond())
			}
			if stat, ok := info.Sys().(*syscall.Stat_t); ok {
				d.attr.Nlink = uint32(stat.Nlink)
			}
		}
	}
	if d.attr.Nlink == 0 {
		d.attr.Nlink = 2
	}
	out.Attr = d.attr
	// Directory attributes are never cached (see CacheConfig): the kernel
	// must see fresh directory mtimes to drop stale dentries.
	out.AttrValid = 0
	out.AttrValidNsec = 0
	return 0
}

// fetchRemoteChildren fetches the directory proto from CAS and populates the
// remoteChildren map. It latches only on success: a failed fetch leaves
// remoteChildren nil so a later call retries, and a transient CAS outage
// does not poison the directory permanently.
func (d *VirtualDir) fetchRemoteChildren(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.remoteChildren != nil {
		return nil
	}

	dir, err := d.v.cas.Directory(ctx, d.digest)
	if err != nil {
		return err
	}

	d.remoteChildren = make(map[string]remoteChild)

	// 1. Register Files
	for _, f := range dir.Files {
		fd := digest.FromProto(f.Digest)
		mode := uint32(syscall.S_IFREG | 0644)
		if f.IsExecutable {
			mode |= 0111
		}
		d.remoteChildren[f.Name] = remoteChild{
			mode:         mode,
			digest:       fd,
			size:         fd.SizeBytes,
			isExecutable: f.IsExecutable,
		}
	}

	// 2. Register Symlinks
	for _, sl := range dir.Symlinks {
		d.remoteChildren[sl.Name] = remoteChild{
			mode:   syscall.S_IFLNK | 0777,
			target: sl.Target,
		}
	}

	// 3. Register child Directories
	for _, childDir := range dir.Directories {
		childDigest := digest.FromProto(childDir.Digest)
		d.remoteChildren[childDir.Name] = remoteChild{
			mode:   syscall.S_IFDIR | 0755,
			digest: childDigest,
		}
	}

	return nil
}

func (d *VirtualDir) populateLocalLowerCacheLocked() {
	if d.localLowerPopulated || d.v.localLower == "" {
		return
	}
	d.localLowerPopulated = true
	d.localLowerFiles = make(map[string]bool)

	physicalPath := filepath.Join(d.v.localLower, d.path())
	entries, err := os.ReadDir(physicalPath)
	if err != nil {
		// If directory doesn't exist physically, we treat it as empty
		return
	}

	for _, entry := range entries {
		d.localLowerFiles[entry.Name()] = true
	}
	logf.Debugf("FUSE: Lazily cached %d localLower entries for %q", len(d.localLowerFiles), d.path())
}

func (d *VirtualDir) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	t0 := time.Now()
	defer func() { d.v.metrics.Record("lookup", time.Since(t0), 0) }()
	d.v.setEntryTimeouts(out)
	logf.Debugf("FUSE: Lookup called on %q inside %q (upperDir: %q)", name, d.path(), d.v.upperDir)
	relChildPath := filepath.Join(d.path(), name)

	// 1. An ENOENT tombstone in the upper layer hides the name entirely.
	if d.lookupTombstoned(relChildPath) {
		logf.Debugf("FUSE: Lookup blocked by ENOENT tombstone for %s", relChildPath)
		return nil, syscall.ENOENT
	}

	// 2. Make sure the remote children metadata is loaded.
	if !d.digest.IsZero() {
		if err := d.fetchRemoteChildren(ctx); err != nil {
			logf.Warnf("FUSE: Lookup failed for lazily fetched dir %s: %v", d.digest, err)
			return nil, syscall.EIO
		}
	}

	// 3. Already instantiated in the FUSE tree?
	if childInode := d.GetChild(name); childInode != nil {
		if embed, ok := childInode.Operations().(fs.NodeGetattrer); ok {
			var attrOut fuse.AttrOut
			_ = embed.Getattr(ctx, nil, &attrOut)
			out.Attr = attrOut.Attr
		}
		return childInode, 0
	}

	// 4. Instantiate from one of the three layers, top to bottom:
	// upper, then lower, then remote. A persisted copy-up in the upper
	// layer must shadow the remote entry even when the types differ.
	if inode, errno, ok := d.lookupUpper(ctx, name, relChildPath, out); ok {
		return inode, errno
	}
	if inode, ok := d.lookupLower(ctx, name, relChildPath, out); ok {
		return inode, 0
	}
	if inode, ok := d.lookupRemote(ctx, name, relChildPath, out); ok {
		return inode, 0
	}

	// The layer probing above ran unlocked and can take a while; a
	// concurrent RegisterFiles may have created the child meanwhile and
	// its NotifyEntry can fire before this reply reaches the kernel.
	// Recheck under the locks registrations insert with, so a fresh
	// registration is not masked by a long-lived negative dentry.
	d.v.treeMu.RLock()
	d.childMu.Lock()
	childInode := d.GetChild(name)
	d.childMu.Unlock()
	d.v.treeMu.RUnlock()
	if childInode != nil {
		fillAttrFromNode(ctx, childInode, out)
		return childInode, 0
	}

	// Allow the kernel VFS to cache negative lookups using NegativeTimeout
	return nil, syscall.ENOENT
}

// remoteDirDigest returns the remote tree digest a directory node at name
// inside d must carry so remote children below it stay visible. It is zero
// when the remote layer has no directory there, or when an opaque marker
// says the directory was deleted and recreated (its old remote children
// must not reappear).
func (d *VirtualDir) remoteDirDigest(ctx context.Context, name, relChildPath string) digest.Digest {
	if d.digest.IsZero() {
		return digest.Digest{}
	}
	if d.v.upperDir != "" {
		if _, err := os.Stat(filepath.Join(d.v.upperDir, relChildPath) + ".sitc_opaque"); err == nil {
			return digest.Digest{}
		}
	}
	if err := d.fetchRemoteChildren(ctx); err != nil {
		return digest.Digest{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if rChild, ok := d.remoteChildren[name]; ok && rChild.mode&syscall.S_IFMT == syscall.S_IFDIR {
		return rChild.digest
	}
	return digest.Digest{}
}

// opaque reports whether this directory was deleted and recreated: the
// lower and remote layers below it must stay hidden so the old children
// do not resurface.
func (d *VirtualDir) opaque() bool {
	if d.v.upperDir == "" {
		return false
	}
	relPath := d.path()
	if relPath == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(d.v.upperDir, relPath) + ".sitc_opaque")
	return err == nil
}

// lookupTombstoned reports whether the path is hidden by a deletion marker
// in the upper layer.
func (d *VirtualDir) lookupTombstoned(relChildPath string) bool {
	if d.v.upperDir == "" {
		return false
	}
	tombstonePath := filepath.Join(d.v.upperDir, relChildPath+".sitc_tombstone")
	_, err := os.Stat(tombstonePath)
	return err == nil
}

// lookupRemote instantiates a child from the remote CAS tree metadata.
// It returns ok=false when the name is not a remote child.
func (d *VirtualDir) lookupRemote(ctx context.Context, name, relChildPath string, out *fuse.EntryOut) (*fs.Inode, bool) {
	if d.digest.IsZero() {
		return nil, false
	}
	d.mu.Lock()
	rChild, found := d.remoteChildren[name]
	d.mu.Unlock()
	if !found {
		return nil, false
	}

	var inode *fs.Inode
	d.v.treeMu.Lock()
	if existing := d.GetChild(name); existing != nil {
		// A concurrent registration created the child first; serve it.
		d.v.treeMu.Unlock()
		fillAttrFromNode(ctx, existing, out)
		return existing, true
	}
	switch rChild.mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		dirNode := d.v.newDirNode(relChildPath, d.v.attrNow(rChild.mode, 0, 2), rChild.digest)
		inode = d.addChildLocked(ctx, name, dirNode, syscall.S_IFDIR)
		out.Attr = dirNode.attr
	case syscall.S_IFLNK:
		slNode := d.v.newSymlinkNode(rChild.target)
		inode = d.addChildLocked(ctx, name, slNode, syscall.S_IFLNK)
		out.Attr = fuse.Attr{
			Mode:  syscall.S_IFLNK | 0777,
			Owner: d.v.owner,
			Size:  uint64(len(rChild.target)),
			Nlink: 1,
		}
	default:
		fileNode := d.v.newFileNode(relChildPath, d.v.attrNow(rChild.mode, uint64(rChild.size), 1), rChild.digest.Hash, rChild.size, true)
		inode = d.addChildLocked(ctx, name, fileNode, syscall.S_IFREG)
		out.Attr = fileNode.attr
	}
	d.v.treeMu.Unlock()

	logf.Debugf("FUSE: Lookup dynamically instantiated remote child: %s (mode: %d)", relChildPath, rChild.mode)
	return inode, true
}

// lookupUpper instantiates a child from a physical entry in the upper layer.
// It returns ok=false when the upper layer has no such entry.
func (d *VirtualDir) lookupUpper(ctx context.Context, name, relChildPath string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno, bool) {
	if d.v.upperDir == "" {
		return nil, 0, false
	}
	upperPath := filepath.Join(d.v.upperDir, relChildPath)
	info, err := os.Lstat(upperPath)
	if err != nil {
		return nil, 0, false
	}
	// Double check: verify no stale tombstones
	if _, err := os.Stat(upperPath + ".sitc_tombstone"); !os.IsNotExist(err) {
		return nil, 0, false
	}

	switch {
	case info.IsDir():
		// A directory in both the upper and remote layers is one merged
		// directory: it keeps the remote digest so the remote children
		// below stay visible.
		dirNode := d.v.newDirNode(relChildPath, d.v.attrFromInfo(info, syscall.S_IFDIR, statNlink(info, 2)), d.remoteDirDigest(ctx, name, relChildPath))
		inode, added := d.addChild(ctx, name, dirNode, syscall.S_IFDIR)
		if !added {
			fillAttrFromNode(ctx, inode, out)
			return inode, 0, true
		}
		logf.Debugf("FUSE: Lookup dynamically mapped upper directory: %s", relChildPath)
		out.Attr = dirNode.attr
		return inode, 0, true
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(upperPath)
		if err != nil {
			logf.Warnf("FUSE: Failed to read physical symlink %s: %v", upperPath, err)
			return nil, syscall.EIO, true
		}
		slNode := d.v.newSymlinkNode(target)
		inode, added := d.addChild(ctx, name, slNode, syscall.S_IFLNK)
		if !added {
			fillAttrFromNode(ctx, inode, out)
			return inode, 0, true
		}
		logf.Debugf("FUSE: Lookup dynamically mapped upper symlink: %s -> %s", relChildPath, target)
		out.Attr = fuse.Attr{
			Mode:  syscall.S_IFLNK | 0777,
			Owner: d.v.owner,
			Size:  uint64(len(target)),
			Nlink: 1,
		}
		return inode, 0, true
	default:
		fileNode := d.v.newFileNode(relChildPath, d.v.attrFromInfo(info, syscall.S_IFREG, statNlink(info, 1)), "", info.Size(), false)
		inode, added := d.addChild(ctx, name, fileNode, syscall.S_IFREG)
		if !added {
			fillAttrFromNode(ctx, inode, out)
			return inode, 0, true
		}
		logf.Debugf("FUSE: Lookup dynamically mapped upper file: %s", relChildPath)
		out.Attr = fileNode.attr
		return inode, 0, true
	}
}

// fillAttrFromNode fills out from an already instantiated child.
func fillAttrFromNode(ctx context.Context, inode *fs.Inode, out *fuse.EntryOut) {
	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
}

// lookupLower instantiates a child from a physical entry in the read-only
// lower layer. It returns ok=false when the lower layer has no such entry.
func (d *VirtualDir) lookupLower(ctx context.Context, name, relChildPath string, out *fuse.EntryOut) (*fs.Inode, bool) {
	if d.v.localLower == "" {
		return nil, false
	}
	// A deleted-and-recreated directory hides its old lower children.
	if d.opaque() {
		return nil, false
	}
	d.localLowerMu.Lock()
	d.populateLocalLowerCacheLocked()
	exists := d.localLowerFiles[name]
	d.localLowerMu.Unlock()
	if !exists {
		return nil, false
	}

	localLowerPath := filepath.Join(d.v.localLower, relChildPath)
	info, err := os.Lstat(localLowerPath)
	if err != nil {
		return nil, false
	}

	var inode *fs.Inode
	switch {
	case info.IsDir():
		// Like the upper layer: a lower directory that also exists
		// remotely keeps the remote digest for the merged view.
		dirNode := d.v.newDirNode(relChildPath, d.v.attrFromInfo(info, syscall.S_IFDIR, 2), d.remoteDirDigest(ctx, name, relChildPath))
		inode, _ = d.addChild(ctx, name, dirNode, syscall.S_IFDIR)
	case info.Mode()&os.ModeSymlink != 0:
		target, _ := os.Readlink(localLowerPath)
		slNode := d.v.newSymlinkNode(target)
		inode, _ = d.addChild(ctx, name, slNode, syscall.S_IFLNK)
	default:
		fileNode := d.v.newFileNode(relChildPath, d.v.attrFromInfo(info, syscall.S_IFREG, 1), "", info.Size(), false)
		inode, _ = d.addChild(ctx, name, fileNode, syscall.S_IFREG)
	}
	logf.Debugf("FUSE: Dynamically mapped local lower file to FUSE: %s", relChildPath)
	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
	return inode, true
}

func (d *VirtualDir) Opendir(ctx context.Context) syscall.Errno {
	logf.Debugf("FUSE: Opendir called on directory: %q (lazy)", d.path())
	return 0
}

func (d *VirtualDir) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	t0 := time.Now()
	defer func() { d.v.metrics.Record("readdir", time.Since(t0), 0) }()
	logf.Debugf("FUSE: Readdir called on directory: %q", d.path())

	if !d.digest.IsZero() {
		if err := d.fetchRemoteChildren(ctx); err != nil {
			logf.Warnf("FUSE: Readdir failed for lazily fetched dir %s: %v", d.digest, err)
			return nil, syscall.EIO
		}
	}

	names := make(map[string]uint32) // name -> mode

	// 1. Add current FUSE in-memory children (the live tree view).
	for name, childInode := range d.Children() {
		names[name] = childInode.Mode() & syscall.S_IFMT
	}

	// 2. Add Layer 1 (upperDir) entries. Like lookup, the upper layer
	// wins over lower and remote, so it is merged first.
	if d.v.upperDir != "" {
		upperPath := filepath.Join(d.v.upperDir, d.path())
		if entries, err := os.ReadDir(upperPath); err == nil {
			for _, entry := range entries {
				name := entry.Name()
				if strings.HasSuffix(name, ".sitc_tombstone") || strings.HasSuffix(name, ".sitc_opaque") {
					continue
				}
				if _, ok := names[name]; ok {
					continue
				}
				info, err := entry.Info()
				if err != nil {
					continue
				}
				var mode uint32
				if info.IsDir() {
					mode = syscall.S_IFDIR
				} else if info.Mode()&os.ModeSymlink != 0 {
					mode = syscall.S_IFLNK
				} else {
					mode = syscall.S_IFREG
				}
				names[name] = mode
			}
		}
	}

	// 3. Add Layer 2 (localLower) entries, unless the directory was
	// deleted and recreated (opaque): then its old lower children stay
	// hidden.
	if d.v.localLower != "" && !d.opaque() {
		localLowerPath := filepath.Join(d.v.localLower, d.path())
		if entries, err := os.ReadDir(localLowerPath); err == nil {
			for _, entry := range entries {
				name := entry.Name()
				relChildPath := filepath.Join(d.path(), name)

				// Skip if blocked by tombstone
				if d.v.upperDir != "" {
					tombstonePath := filepath.Join(d.v.upperDir, relChildPath+".sitc_tombstone")
					if _, err := os.Stat(tombstonePath); err == nil {
						continue
					}
				}

				if _, ok := names[name]; ok {
					continue
				}

				info, err := entry.Info()
				if err != nil {
					continue
				}
				var mode uint32
				if info.IsDir() {
					mode = syscall.S_IFDIR
				} else if info.Mode()&os.ModeSymlink != 0 {
					mode = syscall.S_IFLNK
				} else {
					mode = syscall.S_IFREG
				}
				names[name] = mode
			}
		}
	}

	// 4. Add Layer 3 (remote) children, unless tombstoned.
	if !d.digest.IsZero() {
		d.mu.Lock()
		remote := make(map[string]uint32, len(d.remoteChildren))
		for name, rChild := range d.remoteChildren {
			remote[name] = rChild.mode & syscall.S_IFMT
		}
		d.mu.Unlock()
		for name, mode := range remote {
			if _, ok := names[name]; ok {
				continue
			}
			if d.lookupTombstoned(filepath.Join(d.path(), name)) {
				continue
			}
			names[name] = mode
		}
	}

	var list []fuse.DirEntry
	for name, mode := range names {
		list = append(list, fuse.DirEntry{
			Name: name,
			Mode: mode,
		})
	}

	return fs.NewListDirStream(list), 0
}
