// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Directory mutations. Everything here writes to the upper layer: new
// entries, tombstones for deletions and the rename machinery.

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
	"golang.org/x/sys/unix"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/sitc/internal/logf"
)

var _ = (fs.NodeCreater)((*VirtualDir)(nil))
var _ = (fs.NodeMkdirer)((*VirtualDir)(nil))
var _ = (fs.NodeSymlinker)((*VirtualDir)(nil))
var _ = (fs.NodeUnlinker)((*VirtualDir)(nil))
var _ = (fs.NodeRmdirer)((*VirtualDir)(nil))
var _ = (fs.NodeSetattrer)((*VirtualDir)(nil))
var _ = (fs.NodeMknoder)((*VirtualDir)(nil))
var _ = (fs.NodeRenamer)((*VirtualDir)(nil))
var _ = (fs.NodeLinker)((*VirtualDir)(nil))

// writeTombstone creates the deletion marker for an upper path.
func writeTombstone(upperPath string) error {
	tombstonePath := upperPath + ".sitc_tombstone"
	if err := os.MkdirAll(filepath.Dir(tombstonePath), 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(tombstonePath, os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	return f.Close()
}

func (d *VirtualDir) Create(ctx context.Context, name string, flags uint32, mode uint32, out *fuse.EntryOut) (inode *fs.Inode, fh fs.FileHandle, fuseFlags uint32, errno syscall.Errno) {
	d.v.treeMu.Lock()
	defer d.v.treeMu.Unlock()

	if d.v.upperDir == "" {
		return nil, nil, 0, syscall.EROFS
	}

	relChildPath := filepath.Join(d.path(), name)
	upperPath := filepath.Join(d.v.upperDir, relChildPath)

	// 1. Materialize missing lower/remote parents with their visible modes.
	if errno := d.ensureUpperDirLocked(); errno != 0 {
		return nil, nil, 0, errno
	}

	// 2. Physically create the file inside upper ext4 directory using raw syscall.Open
	fd, err := syscall.Open(upperPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_TRUNC, mode)
	if err != nil {
		logf.Warnf("FUSE: Create failed inside upper via syscall: %v", err)
		return nil, nil, 0, toErrno(err)
	}
	// The kernel already applied the caller's umask to mode. Restore it on
	// the new descriptor so the daemon's own umask, inherited from whoever
	// started it, cannot narrow the file a second time.
	if err := syscall.Fchmod(fd, mode&07777); err != nil {
		_ = syscall.Close(fd)
		logf.Warnf("FUSE: Create failed to set mode on %s: %v", relChildPath, err)
		return nil, nil, 0, toErrno(err)
	}
	logf.Debugf("FUSE: Create succeeded on %q (fd: %d)", relChildPath, fd)

	// 3. Remove any stale tombstones inside upper; a leftover tombstone
	// would hide the file just created.
	if err := os.Remove(upperPath + ".sitc_tombstone"); err != nil && !os.IsNotExist(err) {
		logf.Warnf("FUSE: Failed to remove stale tombstone for %s: %v", relChildPath, err)
	}

	// 4. Instantiate VirtualFileNode inside FUSE in-memory tree
	fileNode := d.v.newFileNode(relChildPath, d.v.attrNow(mode|syscall.S_IFREG, 0, 1), "", 0, false)
	inode = d.addChildLocked(ctx, name, fileNode, syscall.S_IFREG)

	logf.Debugf("FUSE: Dynamically created regular file via FUSE: %s", relChildPath)

	// Populate Getattr out attributes
	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}

	d.v.setEntryTimeouts(out)

	// Return a FileHandle wrapping the physical file descriptor.
	localFH := &VirtualFileHandle{
		v:         d.v,
		fd:        fd,
		state:     fhOpen,
		node:      fileNode,
		localPath: upperPath,
		flags:     syscall.O_RDWR,
	}
	localFH.cond = sync.NewCond(&localFH.mu)
	d.v.fdPool.Register(localFH)
	return inode, localFH, 0, 0
}

func (d *VirtualDir) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (inode *fs.Inode, errno syscall.Errno) {
	d.v.treeMu.Lock()
	defer d.v.treeMu.Unlock()

	if d.v.upperDir == "" {
		return nil, syscall.EROFS
	}

	relChildPath := filepath.Join(d.path(), name)
	upperPath := filepath.Join(d.v.upperDir, relChildPath)

	// 1. Materialize missing parents, then create only the requested
	// directory so an existing target still reports EEXIST.
	if errno := d.ensureUpperDirLocked(); errno != 0 {
		logf.Warnf("FUSE: Mkdir failed to create upper parents for %s: %v", relChildPath, errno)
		return nil, errno
	}
	if err := syscall.Mkdir(upperPath, mode&07777); err != nil {
		logf.Warnf("FUSE: Mkdir failed inside upper: %v", err)
		return nil, toErrno(err)
	}
	// The kernel already applied the caller's umask to mode; restore it so
	// the daemon's own umask cannot narrow the directory a second time.
	// This also reinstates a requested setgid bit, which mkdir(2) does not
	// necessarily honor.
	if err := syscall.Chmod(upperPath, mode&07777); err != nil {
		logf.Warnf("FUSE: Mkdir failed to set mode on %s: %v", relChildPath, err)
		return nil, toErrno(err)
	}

	// 2. If the name was deleted from a lower or remote directory before,
	// the recreated directory starts empty: mark it opaque so the old
	// remote children do not merge back in.
	if d.needsTombstone(ctx, name, relChildPath) {
		f, err := os.OpenFile(upperPath+".sitc_opaque", os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			logf.Warnf("FUSE: Mkdir failed to write opaque marker for %s: %v", relChildPath, err)
			return nil, syscall.EIO
		}
		_ = f.Close()
	}

	// 3. Remove any stale tombstones inside upper; a leftover tombstone
	// would hide the directory just created.
	if err := os.Remove(upperPath + ".sitc_tombstone"); err != nil && !os.IsNotExist(err) {
		logf.Warnf("FUSE: Failed to remove stale tombstone for %s: %v", relChildPath, err)
	}

	// 4. Instantiate VirtualDir inside FUSE in-memory tree
	dirNode := d.v.newDirNode(relChildPath, d.v.attrNow(mode|syscall.S_IFDIR, 0, 2), digest.Digest{})
	inode = d.addChildLocked(ctx, name, dirNode, syscall.S_IFDIR)

	logf.Debugf("FUSE: Dynamically created directory via FUSE: %s", relChildPath)

	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
	d.v.setEntryTimeouts(out)

	return inode, 0
}

func (d *VirtualDir) Link(ctx context.Context, target fs.InodeEmbedder, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	logf.Debugf("FUSE: Link (hardlink) called for %q -> target (not supported, returning EPERM to trigger fallback)", name)
	return nil, syscall.EPERM
}

func (d *VirtualDir) Symlink(ctx context.Context, target, name string, out *fuse.EntryOut) (inode *fs.Inode, errno syscall.Errno) {
	d.v.treeMu.Lock()
	defer d.v.treeMu.Unlock()

	if d.v.upperDir == "" {
		return nil, syscall.EROFS
	}

	relChildPath := filepath.Join(d.path(), name)
	upperPath := filepath.Join(d.v.upperDir, relChildPath)

	// 1. Materialize missing lower/remote parents with their visible modes.
	if errno := d.ensureUpperDirLocked(); errno != 0 {
		return nil, errno
	}

	// 2. Create physical symlink inside upper ext4 directory
	if err := os.Symlink(target, upperPath); err != nil {
		logf.Warnf("FUSE: Symlink failed inside upper: %v", err)
		return nil, toErrno(err)
	}

	// 3. Remove any stale tombstones inside upper; a leftover tombstone
	// would hide the file just created.
	if err := os.Remove(upperPath + ".sitc_tombstone"); err != nil && !os.IsNotExist(err) {
		logf.Warnf("FUSE: Failed to remove stale tombstone for %s: %v", relChildPath, err)
	}

	// 4. Instantiate VirtualSymlinkNode inside FUSE in-memory tree
	inode = d.addChildLocked(ctx, name, d.v.newSymlinkNode(target), syscall.S_IFLNK)

	logf.Debugf("FUSE: Dynamically created symlink via FUSE: %s -> %s", relChildPath, target)

	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
	d.v.setEntryTimeouts(out)

	return inode, 0
}

func (d *VirtualDir) Mknod(ctx context.Context, name string, mode, rdev uint32, out *fuse.EntryOut) (inode *fs.Inode, errno syscall.Errno) {
	d.v.treeMu.Lock()
	defer d.v.treeMu.Unlock()

	if d.v.upperDir == "" {
		return nil, syscall.EROFS
	}

	relChildPath := filepath.Join(d.path(), name)
	upperPath := filepath.Join(d.v.upperDir, relChildPath)

	// 1. Materialize missing lower/remote parents with their visible modes.
	if errno := d.ensureUpperDirLocked(); errno != 0 {
		return nil, errno
	}

	// 2. Physically create the node inside upper ext4 directory using raw syscall.Mknod
	err := syscall.Mknod(upperPath, mode, int(rdev))
	if err != nil {
		logf.Warnf("FUSE: Mknod failed inside upper via syscall: %v", err)
		return nil, toErrno(err)
	}
	// The kernel already applied the caller's umask to mode; restore it so
	// the daemon's own umask cannot narrow the node a second time. Chmod by
	// path rather than through a descriptor: opening a FIFO or a device
	// node just to get one could block or have side effects.
	if err := syscall.Chmod(upperPath, mode&07777); err != nil {
		logf.Warnf("FUSE: Mknod failed to set mode on %s: %v", relChildPath, err)
		return nil, toErrno(err)
	}

	// 3. Remove any stale tombstones inside upper; a leftover tombstone
	// would hide the file just created.
	if err := os.Remove(upperPath + ".sitc_tombstone"); err != nil && !os.IsNotExist(err) {
		logf.Warnf("FUSE: Failed to remove stale tombstone for %s: %v", relChildPath, err)
	}

	// 4. Instantiate VirtualFileNode inside FUSE in-memory tree
	fileNode := d.v.newFileNode(relChildPath, d.v.attrNow(mode, 0, 1), "", 0, false)

	var stableMode uint32
	switch mode & syscall.S_IFMT {
	case syscall.S_IFSOCK:
		stableMode = syscall.S_IFSOCK
	case syscall.S_IFIFO:
		stableMode = syscall.S_IFIFO
	case syscall.S_IFCHR:
		stableMode = syscall.S_IFCHR
	case syscall.S_IFBLK:
		stableMode = syscall.S_IFBLK
	default:
		stableMode = syscall.S_IFREG
	}

	inode = d.addChildLocked(ctx, name, fileNode, stableMode)

	logf.Debugf("FUSE: Dynamically created special file via FUSE: %s (mode: %o)", relChildPath, mode)

	// Populate Getattr out attributes
	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
	d.v.setEntryTimeouts(out)

	return inode, 0
}

func (d *VirtualDir) Unlink(ctx context.Context, name string) syscall.Errno {
	d.v.treeMu.Lock()
	defer d.v.treeMu.Unlock()

	if d.v.upperDir == "" {
		return syscall.EROFS
	}

	relChildPath := filepath.Join(d.path(), name)
	upperPath := filepath.Join(d.v.upperDir, relChildPath)

	// 1. If it exists physically inside upper: delete it.
	if _, err := os.Lstat(upperPath); err == nil {
		if err := os.Remove(upperPath); err != nil {
			return syscall.EIO
		}
	}

	// 2. If the name would resurface from the lower or remote layer:
	// write an ENOENT tombstone.
	if d.needsTombstone(ctx, name, relChildPath) {
		if err := writeTombstone(upperPath); err != nil {
			logf.Warnf("FUSE: Failed to write tombstone for %s: %v", relChildPath, err)
			return syscall.EIO
		}
	}

	// 3. Purge from FUSE in-memory child maps
	d.RmChild(name)

	// 4. Bump the parent directory times so the kernel drops its cached
	// entries for this directory.
	d.touchCMtimeNow()

	logf.Debugf("FUSE: Dynamically unlinked file: %s", filepath.Join(d.path(), name))
	return 0
}

func (d *VirtualDir) Rmdir(ctx context.Context, name string) syscall.Errno {
	d.v.treeMu.Lock()
	defer d.v.treeMu.Unlock()

	if d.v.upperDir == "" {
		return syscall.EROFS
	}

	relChildPath := filepath.Join(d.path(), name)
	upperPath := filepath.Join(d.v.upperDir, relChildPath)

	// 1. rmdir requires the merged view of the directory to be empty.
	var remoteDigest digest.Digest
	if childInode := d.GetChild(name); childInode != nil {
		childDir, ok := childInode.Operations().(*VirtualDir)
		if !ok {
			return syscall.ENOTDIR
		}
		if len(childInode.Children()) > 0 {
			return syscall.ENOTEMPTY
		}
		remoteDigest = childDir.digest
	}
	if !d.v.unionDirEmpty(ctx, relChildPath, remoteDigest) {
		return syscall.ENOTEMPTY
	}

	// 2. Remove the upper directory. The emptiness check above only saw
	// tombstone markers inside, so this deletes no user data, and every
	// mutating FUSE operation holds treeMu, so nothing can appear in
	// between. A stale opaque marker goes with it.
	if _, err := os.Lstat(upperPath); err == nil {
		if err := os.RemoveAll(upperPath); err != nil {
			return syscall.EIO
		}
	}
	if err := os.Remove(upperPath + ".sitc_opaque"); err != nil && !os.IsNotExist(err) {
		logf.Warnf("FUSE: Failed to remove opaque marker for %s: %v", relChildPath, err)
	}

	// 3. If the name would resurface from the lower or remote layer:
	// write an ENOENT tombstone.
	if d.needsTombstone(ctx, name, relChildPath) {
		if err := writeTombstone(upperPath); err != nil {
			logf.Warnf("FUSE: Failed to write tombstone for %s: %v", relChildPath, err)
			return syscall.EIO
		}
	}

	// 4. Purge from FUSE tree
	d.RmChild(name)

	// 5. Bump the parent directory times so the kernel drops its cached
	// entries for this directory.
	d.touchCMtimeNow()

	logf.Debugf("FUSE: Dynamically unlinked directory: %s", filepath.Join(d.path(), name))
	return 0
}

// unionDirEmpty reports whether relPath is empty in the merged view: no
// upper entries besides tombstone markers, and no lower or remote entries
// that are not tombstoned. remoteDigest is the directory's remote tree
// digest, zero when the directory has no remote layer.
func (v *VFS) unionDirEmpty(ctx context.Context, relPath string, remoteDigest digest.Digest) bool {
	tombstoned := func(name string) bool {
		if v.upperDir == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(v.upperDir, relPath, name+".sitc_tombstone"))
		return err == nil
	}
	if v.upperDir != "" {
		if entries, err := os.ReadDir(filepath.Join(v.upperDir, relPath)); err == nil {
			for _, e := range entries {
				if !strings.HasSuffix(e.Name(), ".sitc_tombstone") && !strings.HasSuffix(e.Name(), ".sitc_opaque") {
					return false
				}
			}
		}
		// An opaque (deleted and recreated) directory hides its lower
		// and remote layers entirely: only upper contents count.
		if _, err := os.Stat(filepath.Join(v.upperDir, relPath) + ".sitc_opaque"); err == nil {
			return true
		}
	}
	if v.localLower != "" {
		if entries, err := os.ReadDir(filepath.Join(v.localLower, relPath)); err == nil {
			for _, e := range entries {
				if !tombstoned(e.Name()) {
					return false
				}
			}
		}
	}
	if !remoteDigest.IsZero() {
		dir, err := v.cas.Directory(ctx, remoteDigest)
		if err != nil {
			// Unknown contents: refuse to treat the directory as empty.
			return false
		}
		for _, f := range dir.Files {
			if !tombstoned(f.Name) {
				return false
			}
		}
		for _, sl := range dir.Symlinks {
			if !tombstoned(sl.Name) {
				return false
			}
		}
		for _, cd := range dir.Directories {
			if !tombstoned(cd.Name) {
				return false
			}
		}
	}
	return true
}

func (d *VirtualDir) Setattr(ctx context.Context, fh fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	d.attrMu.Lock()
	defer d.attrMu.Unlock()

	if d.v.upperDir == "" {
		return syscall.EROFS
	}

	// 1. Directory attributes only exist in memory.
	if in.Valid&fuse.FATTR_MODE != 0 {
		d.attr.Mode = in.Mode
	}
	// GetMTime handles FATTR_MTIME_NOW: touch-style requests carry
	// unspecified raw fields that must become the current time.
	if t, ok := in.GetMTime(); ok {
		d.attr.Mtime = uint64(t.Unix())
		d.attr.Mtimensec = uint32(t.Nanosecond())
	}
	if in.Valid&(fuse.FATTR_UID|fuse.FATTR_GID) != 0 {
		if in.Valid&fuse.FATTR_UID != 0 {
			d.attr.Uid = in.Uid
		}
		if in.Valid&fuse.FATTR_GID != 0 {
			d.attr.Gid = in.Gid
		}
	}
	out.Attr = d.attr
	return 0
}

func (d *VirtualDir) Rename(ctx context.Context, name string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	d.v.treeMu.Lock()
	defer d.v.treeMu.Unlock()

	// Only plain renames and RENAME_NOREPLACE are supported. Anything
	// else (RENAME_EXCHANGE, RENAME_WHITEOUT) must fail before touching
	// disk or the in-memory tree: go-fuse would otherwise exchange the
	// in-memory children while the physical rename replaced one path.
	if flags&^uint32(unix.RENAME_NOREPLACE) != 0 {
		return syscall.EINVAL
	}

	if d.v.upperDir == "" {
		return syscall.EROFS
	}

	// 1. Resolve physical paths inside upper (Layer 1)
	relSrcPath := filepath.Join(d.path(), name)
	srcUpperPath := filepath.Join(d.v.upperDir, relSrcPath)

	var np *VirtualDir
	if n, ok := newParent.EmbeddedInode().Operations().(*VirtualDir); ok {
		np = n
	} else {
		return syscall.EROFS
	}
	if np.v.upperDir == "" {
		return syscall.EROFS
	}
	relDestPath := filepath.Join(np.relPath, newName)
	destUpperPath := filepath.Join(np.v.upperDir, relDestPath)

	// The kernel checks NOREPLACE against its own dcache; repeat the
	// check against the full union view, which also covers lower- and
	// remote-only destinations.
	if flags&unix.RENAME_NOREPLACE != 0 && np.unionExists(ctx, newName, relDestPath) {
		return syscall.EEXIST
	}

	// 2. If the source only exists in the lower or remote layer,
	// materialize it at the upper source path first so the physical
	// rename below can move it.
	if _, err := os.Lstat(srcUpperPath); os.IsNotExist(err) {
		if errno := d.materializeForRename(ctx, name, relSrcPath, srcUpperPath); errno != 0 {
			return errno
		}
	}

	// 3. Physically rename inside the upper ext4 directory.
	if errno := np.ensureUpperDirLocked(); errno != 0 {
		return errno
	}
	if err := os.Rename(srcUpperPath, destUpperPath); err != nil {
		logf.Warnf("FUSE: Rename failed inside upper: %v", err)
		return toErrno(err)
	}

	// 4. Remove any stale tombstones inside upper dest; a leftover
	// tombstone would hide the renamed file. An opaque marker on a
	// renamed directory travels with it.
	if err := os.Remove(destUpperPath + ".sitc_tombstone"); err != nil && !os.IsNotExist(err) {
		logf.Warnf("FUSE: Failed to remove stale tombstone for %s: %v", relDestPath, err)
	}
	if _, err := os.Lstat(srcUpperPath + ".sitc_opaque"); err == nil {
		if err := os.Rename(srcUpperPath+".sitc_opaque", destUpperPath+".sitc_opaque"); err != nil {
			logf.Warnf("FUSE: Failed to move opaque marker for %s: %v", relSrcPath, err)
		}
	}

	// 5. Hide the source name if it would resurface from the lower or
	// remote layer.
	if d.needsTombstone(ctx, name, relSrcPath) {
		if err := writeTombstone(srcUpperPath); err != nil {
			logf.Warnf("FUSE: Failed to write tombstone for renamed source %s: %v", relSrcPath, err)
			return syscall.EIO
		}
	}

	// 6. Rebind the moved node: update its path recursively and refresh
	// its attributes from the renamed physical file.
	childInode := d.GetChild(name)
	if childInode != nil {
		updateNodePaths(childInode, relDestPath)
		ops := childInode.Operations()
		if fileNode, ok := ops.(*VirtualFileNode); ok {
			if info, err := os.Lstat(destUpperPath); err == nil {
				fileNode.mu.Lock()
				fileNode.attr.Size = uint64(info.Size())
				fileNode.sizeBytes = info.Size()
				fileNode.attr.Mtime = uint64(info.ModTime().Unix())
				fileNode.attr.Mtimensec = uint32(info.ModTime().Nanosecond())
				fileNode.mu.Unlock()
			}
		} else if dirNode, ok := ops.(*VirtualDir); ok {
			if info, err := os.Lstat(destUpperPath); err == nil {
				dirNode.attrMu.Lock()
				dirNode.attr.Mtime = uint64(info.ModTime().Unix())
				dirNode.attr.Mtimensec = uint32(info.ModTime().Nanosecond())
				dirNode.attr.Ctime = uint64(info.ModTime().Unix())
				dirNode.attr.Ctimensec = uint32(info.ModTime().Nanosecond())
				dirNode.attrMu.Unlock()
			}
		}
	}

	// 7. Bump both parent directories times so the kernel drops its
	// cached entries for the source and target names.
	d.touchCMtimeNow()
	if np, ok := newParent.EmbeddedInode().Operations().(*VirtualDir); ok {
		np.touchCMtimeNow()
	}

	logf.Debugf("FUSE: Dynamically renamed VFS node (lazy-mapping deferred): %s -> %s", filepath.Join(d.path(), name), newName)
	return 0
}

// unionExists reports whether name is visible in the merged view of d.
func (d *VirtualDir) unionExists(ctx context.Context, name, relChildPath string) bool {
	if d.lookupTombstoned(relChildPath) {
		return false
	}
	if d.GetChild(name) != nil {
		return true
	}
	if d.v.upperDir != "" {
		if _, err := os.Lstat(filepath.Join(d.v.upperDir, relChildPath)); err == nil {
			return true
		}
	}
	// needsTombstone is exactly "the lower or remote layer serves it".
	return d.needsTombstone(ctx, name, relChildPath)
}

// materializeForRename creates a physical copy of a lower- or remote-layer
// entry at its upper path so a rename can move it. The rename is always
// preceded by a lookup, so the child node is already instantiated: its
// provenance decides where the bytes come from, not the layer scan order. A
// CAS-backed node whose name also has a stale local-lower copy still
// materializes the registered CAS content. Renaming a virtual directory is
// not supported. Must be called with treeMu held.
func (d *VirtualDir) materializeForRename(ctx context.Context, name, relSrcPath, srcUpperPath string) syscall.Errno {
	child := d.GetChild(name)
	if child == nil {
		return 0 // Nothing to materialize; the physical rename reports ENOENT.
	}
	switch n := child.Operations().(type) {
	case *VirtualFileNode:
		n.mu.Lock()
		casBacked, dig, size, mode := n.casBacked, n.digest, n.sizeBytes, n.attr.Mode
		n.mu.Unlock()
		if casBacked {
			// Serve exactly the registered content. A fetch failure is
			// terminal: never fall through to a same-name stale local copy.
			src, err := n.fetchFromCAS(ctx, dig, size)
			if err != nil {
				logf.Warnf("FUSE: Rename failed to fetch remote source %s: %v", relSrcPath, err)
				return syscall.EIO
			}
			if errno := d.ensureUpperDirLocked(); errno != 0 {
				return errno
			}
			if err := copyFile(src, srcUpperPath, os.FileMode(mode&0777)); err != nil {
				return syscall.EIO
			}
			return 0
		}
		// Local file: its bytes live in the read-only lower checkout.
		if d.v.localLower == "" {
			return 0 // Nothing to materialize; the physical rename reports ENOENT.
		}
		localLowerSrc := filepath.Join(d.v.localLower, relSrcPath)
		info, err := os.Lstat(localLowerSrc)
		if err != nil {
			return 0 // Nothing to materialize; the physical rename reports ENOENT.
		}
		if errno := d.ensureUpperDirLocked(); errno != 0 {
			return errno
		}
		if err := copyFile(localLowerSrc, srcUpperPath, info.Mode()); err != nil {
			return syscall.EIO
		}
	case *VirtualSymlinkNode:
		n.mu.Lock()
		target := n.target
		n.mu.Unlock()
		if errno := d.ensureUpperDirLocked(); errno != 0 {
			return errno
		}
		if err := os.Symlink(target, srcUpperPath); err != nil {
			return syscall.EIO
		}
	case *VirtualDir:
		// A directory that only exists in the lower or remote layer (an
		// upper directory would already be at srcUpperPath) cannot be
		// renamed: its children are not materialized.
		logf.Warnf("FUSE: Rename of virtual directory %s is not supported", relSrcPath)
		return syscall.ENOTSUP
	}
	return 0
}

func updateNodePaths(node *fs.Inode, newRelPath string) {
	if node == nil {
		return
	}
	ops := node.Operations()
	if fileNode, ok := ops.(*VirtualFileNode); ok {
		fileNode.setPath(newRelPath)
		logf.Debugf("FUSE: Recursively updated file node path to %q", newRelPath)
	} else if dirNode, ok := ops.(*VirtualDir); ok {
		dirNode.setPath(newRelPath)
		logf.Debugf("FUSE: Recursively updated dir node path to %q", newRelPath)
		for name, child := range node.Children() {
			updateNodePaths(child, filepath.Join(newRelPath, name))
		}
	}
}

// setPath records the directory's new path after a rename.
func (d *VirtualDir) setPath(p string) {
	d.attrMu.Lock()
	defer d.attrMu.Unlock()
	d.relPath = p
}

// touchCMtimeNow bumps the directory's ctime/mtime to now, which also makes
// the kernel drop cached dentries for this directory.
func (d *VirtualDir) touchCMtimeNow() {
	now := time.Now()
	d.attrMu.Lock()
	d.attr.Mtime = uint64(now.Unix())
	d.attr.Mtimensec = uint32(now.Nanosecond())
	d.attr.Ctime = uint64(now.Unix())
	d.attr.Ctimensec = uint32(now.Nanosecond())
	d.attrMu.Unlock()
}

// needsTombstone reports whether name would resurface from the lower or
// remote layer after its in-memory child is dropped, so a deletion must
// leave an ENOENT tombstone behind.
func (d *VirtualDir) needsTombstone(ctx context.Context, name, relChildPath string) bool {
	if d.v.localLower != "" {
		if _, err := os.Lstat(filepath.Join(d.v.localLower, relChildPath)); err == nil {
			return true
		}
	}
	if !d.digest.IsZero() {
		if err := d.fetchRemoteChildren(ctx); err == nil {
			d.mu.Lock()
			_, found := d.remoteChildren[name]
			d.mu.Unlock()
			if found {
				return true
			}
		}
	}
	return false
}
