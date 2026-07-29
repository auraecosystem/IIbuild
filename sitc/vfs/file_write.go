// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// File mutations: attribute changes and the copy-up that moves a lower- or
// remote-layer file into the upper layer before it can be modified.

package vfs

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/sitc/internal/logf"
)

var _ = (fs.NodeSetattrer)((*VirtualFileNode)(nil))

func (f *VirtualFileNode) Setattr(ctx context.Context, fh fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if f.v.upperDir == "" {
		return syscall.EROFS
	}
	if in.Valid&fuse.FATTR_SIZE != 0 {
		if errno := f.ensureUpperParent(); errno != 0 {
			return errno
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	upperPath := filepath.Join(f.v.upperDir, f.relPath)
	exists := false
	if _, err := os.Lstat(upperPath); err == nil {
		exists = true
	}

	// 1. FATTR_SIZE. The size change must survive on disk, so a file that
	// only exists in the lower or remote layer is copied up first. For a
	// truncation to zero the old content is not needed and an empty upper
	// file is enough.
	if in.Valid&fuse.FATTR_SIZE != 0 {
		if !exists {
			if errno := f.copyUpLocked(ctx, upperPath, in.Size == 0); errno != 0 {
				return errno
			}
			exists = true
		}
		if err := os.Truncate(upperPath, int64(in.Size)); err != nil {
			logf.Warnf("FUSE: Setattr Truncate failed for %s: %v", upperPath, err)
			return toErrno(err)
		}
		logf.Debugf("FUSE: Successfully truncated physical upper file %s to size: %d bytes", f.relPath, in.Size)
		f.attr.Size = in.Size
		f.sizeBytes = int64(in.Size)
		f.contentChangedLocked()
	}

	// 2. FATTR_MODE
	if in.Valid&fuse.FATTR_MODE != 0 {
		if exists {
			if err := syscall.Chmod(upperPath, in.Mode&0o7777); err != nil {
				logf.Warnf("FUSE: Setattr Chmod failed for %s: %v", upperPath, err)
				return toErrno(err)
			}
			logf.Debugf("FUSE: Successfully chmod upper file %s to %#o", f.relPath, in.Mode&0o7777)
		}
		f.attr.Mode = in.Mode
	}

	// 3. FATTR_MTIME / FATTR_MTIME_NOW (and FATTR_ATIME / FATTR_ATIME_NOW)
	if in.Valid&(fuse.FATTR_MTIME|fuse.FATTR_MTIME_NOW|fuse.FATTR_ATIME|fuse.FATTR_ATIME_NOW) != 0 {
		// GetMTime/GetATime handle the NOW bits: a touch-style request
		// carries FATTR_MTIME|FATTR_MTIME_NOW with unspecified raw
		// fields, which must become the current time, not the epoch.
		oldMtime := time.Unix(int64(f.attr.Mtime), int64(f.attr.Mtimensec))
		mtime := oldMtime
		if t, ok := in.GetMTime(); ok {
			mtime = t
		}
		// Default atime is f.attr.Atime if set, else the old mtime.
		atime := oldMtime
		if f.attr.Atime != 0 {
			atime = time.Unix(int64(f.attr.Atime), int64(f.attr.Atimensec))
		}
		if t, ok := in.GetATime(); ok {
			atime = t
		}

		if exists {
			if err := os.Chtimes(upperPath, atime, mtime); err != nil {
				logf.Warnf("FUSE: Setattr Chtimes failed for %s: %v", upperPath, err)
				return toErrno(err)
			}
			logf.Debugf("FUSE: Successfully synced physical mtime for %s to %v", f.relPath, mtime)
		} else {
			logf.Debugf("FUSE: Successfully updated in-memory mtime for virtual file %s to %v", f.relPath, mtime)
		}

		f.attr.Mtime = uint64(mtime.Unix())
		f.attr.Mtimensec = uint32(mtime.Nanosecond())
		f.attr.Atime = uint64(atime.Unix())
		f.attr.Atimensec = uint32(atime.Nanosecond())
	}

	// 4. FATTR_UID / FATTR_GID (Ownership emulation)
	if in.Valid&(fuse.FATTR_UID|fuse.FATTR_GID) != 0 {
		if in.Valid&fuse.FATTR_UID != 0 {
			f.attr.Uid = in.Uid
		}
		if in.Valid&fuse.FATTR_GID != 0 {
			f.attr.Gid = in.Gid
		}
		logf.Debugf("FUSE: Successfully updated in-memory owner for %s to UID:%d GID:%d", f.relPath, f.attr.Uid, f.attr.Gid)
	}

	out.Attr = f.attr
	return 0
}

// copyUpLocked materializes the file's current content at its upper path.
// With empty=true the content is skipped and an empty file is created.
// The upper parent must already exist. Must be called with f.mu held.
func (f *VirtualFileNode) copyUpLocked(ctx context.Context, upperPath string, empty bool) syscall.Errno {
	mode := os.FileMode(f.attr.Mode & 0777)

	var srcPath string
	if !empty {
		if f.casBacked {
			p, err := f.fetchFromCAS(ctx, f.digest, f.sizeBytes)
			if err != nil {
				logf.Warnf("FUSE: Copy-up fetch failed for %s: %v", f.relPath, err)
				return syscall.EIO
			}
			srcPath = p
		} else if f.v.localLower != "" {
			p := filepath.Join(f.v.localLower, f.relPath)
			if _, err := os.Lstat(p); err == nil {
				srcPath = p
			}
		}
	}
	if srcPath == "" {
		file, err := os.OpenFile(upperPath, os.O_CREATE|os.O_WRONLY, mode)
		if err != nil {
			logf.Warnf("FUSE: Copy-up failed to create %s: %v", upperPath, err)
			return syscall.EIO
		}
		// OpenFile applies the daemon's umask when it creates the upper.
		// Chmod on the open descriptor restores the virtual file's exact
		// mode without changing the process-global umask.
		if err := file.Chmod(mode); err != nil {
			_ = file.Close()
			logf.Warnf("FUSE: Copy-up failed to set mode on %s: %v", upperPath, err)
			return syscall.EIO
		}
		if err := file.Close(); err != nil {
			logf.Warnf("FUSE: Copy-up failed to close %s: %v", upperPath, err)
			return syscall.EIO
		}
		return 0
	}
	if err := copyFile(srcPath, upperPath, mode); err != nil {
		logf.Warnf("FUSE: Copy-up failed for %s: %v", f.relPath, err)
		return syscall.EIO
	}
	return 0
}

// setPath records the file's new path after a rename.
func (f *VirtualFileNode) setPath(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.relPath = p
}
