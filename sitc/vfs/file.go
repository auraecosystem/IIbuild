// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/sitc/internal/logf"
)

// VirtualFileNode represents a virtual file node backed by a CAS blob.
type VirtualFileNode struct {
	fs.Inode
	v    *VFS
	mu   sync.Mutex
	attr fuse.Attr
	// digest is the file's content hash. It is set for CAS-backed nodes and
	// may also be filled in for a local file after Getxattr hashes it, so it
	// is not by itself a "served from CAS" signal.
	digest string
	// casBacked is true when the node's content lives in the shared CAS
	// (a remote tree child or a registered output), false for a file whose
	// bytes live in the upper or lower layer. It decides where reads,
	// copy-up and rename materialization take their content from. A byte
	// mutation clears it; a registration sets it.
	casBacked bool
	// contentGen changes after every completed content mutation and every
	// non-no-op registration.
	contentGen uint64
	sizeBytes  int64
	relPath    string
}

var _ = (fs.NodeGetattrer)((*VirtualFileNode)(nil))
var _ = (fs.NodeOpener)((*VirtualFileNode)(nil))
var _ = (fs.NodeGetxattrer)((*VirtualFileNode)(nil))

func (f *VirtualFileNode) Getxattr(ctx context.Context, attr string, dest []byte) (uint32, syscall.Errno) {
	t0 := time.Now()
	defer func() { f.v.metrics.Record("getxattr", time.Since(t0), 0) }()
	if attr == "google.digest.sha256" || attr == "user.sha256" {
		var digest string
		var relPath string
		for digest == "" {
			f.mu.Lock()
			digest = f.digest
			relPath = f.relPath
			generation := f.contentGen
			f.mu.Unlock()
			if digest != "" {
				break
			}

			key := fmt.Sprintf("%p:%d", f, generation)
			v, err, _ := f.v.digestGroup.Do(key, func() (any, error) {
				return f.computeDigest()
			})
			if err != nil {
				logf.Warnf("FUSE: Failed to compute digest for %s: %v", relPath, err)
				return 0, syscall.EIO
			}
			computed := v.(string)
			var noDigest bool
			f.mu.Lock()
			switch {
			case f.digest != "":
				digest = f.digest
			case f.contentGen != generation:
				// Retry under the new generation.
			case !f.casBacked:
				f.digest = computed
				digest = computed
			default:
				// CAS-backed with no digest: a registration carried an
				// empty hash. Nothing can satisfy the loop, so report the
				// broken node instead of retrying forever.
				noDigest = true
			}
			f.mu.Unlock()
			if noDigest {
				logf.Warnf("FUSE: CAS-backed node %s has no digest; refusing to serve one", relPath)
				return 0, syscall.EIO
			}
		}

		logf.Debugf("FUSE: getxattr query %q for file %s (Digest: %s)", attr, relPath, digest)
		data := []byte(digest)
		if len(dest) == 0 {
			return uint32(len(data)), 0
		}
		if len(dest) < len(data) {
			// The getxattr contract: report the full size with ERANGE
			// instead of handing out truncated hash data.
			return uint32(len(data)), syscall.ERANGE
		}
		n := copy(dest, data)
		return uint32(n), 0
	}
	return 0, syscall.ENODATA
}

func (f *VirtualFileNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	t0 := time.Now()
	defer func() { f.v.metrics.Record("getattr", time.Since(t0), 0) }()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.v.upperDir != "" {
		upperPath := filepath.Join(f.v.upperDir, f.relPath)
		var st syscall.Stat_t
		if err := syscall.Lstat(upperPath, &st); err == nil {
			f.attr.Size = uint64(st.Size)
			f.sizeBytes = st.Size
			f.attr.Mode = st.Mode
			f.attr.Mtime = uint64(st.Mtim.Sec)
			f.attr.Mtimensec = uint32(st.Mtim.Nsec)
			f.attr.Nlink = uint32(st.Nlink)
		}
	}
	if f.attr.Nlink == 0 {
		f.attr.Nlink = 1
	}
	out.Attr = f.attr
	return 0
}

func (f *VirtualFileNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	t0 := time.Now()
	defer func() { f.v.metrics.Record("open", time.Since(t0), 0) }()
	f.mu.Lock()
	relPath := f.relPath
	dig := f.digest
	casBacked := f.casBacked
	mode := f.attr.Mode
	sizeBytes := f.sizeBytes
	f.mu.Unlock()
	logf.Debugf("FUSE: Open called on %q (Flags: %d, Digest: %q, localLower: %q, upperDir: %q)", relPath, flags, dig, f.v.localLower, f.v.upperDir)
	var localPath string
	// isUpper marks localPath as the private upper copy, the only place
	// where O_TRUNC may reach the physical open.
	var isUpper bool
	var createUpper bool
	isWrite := flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0

	// The upper layer wins over everything below it.
	if f.v.upperDir != "" {
		upperPath := filepath.Join(f.v.upperDir, relPath)
		if _, err := os.Stat(upperPath); err == nil {
			localPath = upperPath
			isUpper = true
			logf.Debugf("FUSE: Direct SSD read/write for local upper file: %s", relPath)
		}
	}

	// A write to a file that only exists in the lower or remote layer has
	// to copy it up first.
	if localPath == "" && isWrite && f.v.upperDir != "" {
		upperPath := filepath.Join(f.v.upperDir, relPath)
		if errno := f.ensureUpperParent(); errno != 0 {
			return nil, 0, errno
		}

		if flags&uint32(syscall.O_TRUNC) != 0 {
			// A truncating open does not need the old content. The final
			// syscall.Open creates and truncates the upper in one step.
			localPath = upperPath
			createUpper = true
		}

		if localPath == "" {
			var srcPath string
			if !casBacked && f.v.localLower != "" {
				srcPath = filepath.Join(f.v.localLower, relPath)
			} else if casBacked {
				if pth, err := f.fetchFromCAS(ctx, dig, sizeBytes); err == nil {
					srcPath = pth
				}
			}

			if srcPath != "" {
				tCopy := time.Now()
				err := copyFile(srcPath, upperPath, os.FileMode(mode&0777))
				f.v.metrics.Record("local_copy_up", time.Since(tCopy), 0)
				if err == nil {
					localPath = upperPath
					logf.Debugf("FUSE: Successfully copied up file to upper for writing: %s", relPath)
				} else {
					logf.Warnf("FUSE: Copy-up failed for %s: %v", relPath, err)
					return nil, 0, syscall.EIO
				}
			} else {
				// The old bytes are unavailable and truncation intent is
				// unknowable here: the kernel delivers an O_TRUNC open as
				// a plain open followed by SETATTR size=0. Do not
				// fabricate an empty file. Hand out a handle without a
				// descriptor instead: if the kernel's truncate follows,
				// Setattr materializes the file and the first operation
				// opens it lazily; without a truncate, operations fail
				// rather than destroying the content.
				logf.Warnf("FUSE: Fetch failed for %s opened for writing. Deferring the physical open.", relPath)
				fh := &VirtualFileHandle{
					v:         f.v,
					fd:        -1,
					state:     fhClosed,
					node:      f,
					localPath: upperPath,
					flags:     int(flags &^ uint32(syscall.O_CREAT|syscall.O_EXCL|syscall.O_TRUNC)),
				}
				fh.cond = sync.NewCond(&fh.mu)
				f.v.fdPool.RegisterDeferred(fh)
				// Deferred handles are always upper-backed (materialized
				// on first write): direct I/O, no page cache.
				return fh, fuse.FOPEN_DIRECT_IO, 0
			}
		}
		// Every copy-up branch above lands on the upper copy on success.
		isUpper = localPath != ""
	}

	// The lower layer is a read-only physical checkout.
	if localPath == "" && !casBacked && f.v.localLower != "" {
		if isWrite {
			return nil, 0, syscall.EROFS
		}
		localPath = filepath.Join(f.v.localLower, relPath)
		logf.Debugf("FUSE: Direct SSD read for local lower file: %s", relPath)
	}

	// Last resort is the remote CAS, also read-only.
	if localPath == "" {
		if !casBacked {
			logf.Debugf("FUSE: File %q does not exist in any Layer. Returning ENOENT.", relPath)
			return nil, 0, syscall.ENOENT
		}
		if isWrite {
			return nil, 0, syscall.EROFS
		}
		logf.Debugf("FUSE: Cache miss! Fetching %s (%d bytes) from RBE-CAS...", dig, sizeBytes)
		pth, err := f.fetchFromCAS(ctx, dig, sizeBytes)
		if err != nil {
			logf.Warnf("FUSE: Failed to fetch file %s: %v", dig, err)
			return nil, 0, toErrno(err)
		}
		localPath = pth
	}

	// Drop creation flags; the physical file already exists. O_TRUNC is
	// kept only for the private upper copy: it must never truncate the
	// shared CAS blob or the read-only lower checkout.
	cleanFlags := flags &^ (syscall.O_CREAT | syscall.O_EXCL)
	if createUpper {
		cleanFlags |= syscall.O_CREAT
	}
	if !isUpper {
		cleanFlags &^= syscall.O_TRUNC
	}
	if isUpper && f.v.afterUpperSelect != nil {
		f.v.afterUpperSelect()
	}
	fd, serr := syscall.Open(localPath, int(cleanFlags), mode&0777)
	if serr == syscall.ENOENT && isUpper && !isWrite && casBacked && !createUpper {
		// Ingest published this output to the CAS and then removed the
		// upper copy that step 1 selected. The blob exists by the time the
		// file disappears, so read it there instead.
		logf.Debugf("FUSE: Upper copy of %q was ingested during open; reading from CAS", relPath)
		pth, err := f.fetchFromCAS(ctx, dig, sizeBytes)
		if err != nil {
			logf.Warnf("FUSE: Failed to fetch file %s after upper handoff: %v", dig, err)
			return nil, 0, toErrno(err)
		}
		localPath = pth
		isUpper = false
		cleanFlags &^= syscall.O_TRUNC
		fd, serr = syscall.Open(localPath, int(cleanFlags), mode&0777)
	}
	if serr != nil {
		logf.Warnf("FUSE: Open syscall failed for %s (Flags: %d): %v", localPath, cleanFlags, serr)
		return nil, 0, toErrno(serr)
	}
	if createUpper {
		// The physical create is subject to the daemon's umask, but this
		// upper represents an existing virtual file whose mode is already
		// established. Restore it on the new descriptor before publishing
		// the handle or recording the truncation.
		if serr := syscall.Fchmod(fd, mode&0777); serr != nil {
			_ = syscall.Close(fd)
			logf.Warnf("FUSE: Failed to set mode on new upper %s: %v", localPath, serr)
			return nil, 0, toErrno(serr)
		}
	}
	if isUpper && cleanFlags&uint32(syscall.O_TRUNC) != 0 {
		f.mu.Lock()
		f.attr.Size = 0
		f.sizeBytes = 0
		f.contentChangedLocked()
		f.mu.Unlock()
	}
	logf.Debugf("FUSE: Open succeeded on %q (fd: %d)", relPath, fd)

	fh := &VirtualFileHandle{
		v:         f.v,
		fd:        fd,
		state:     fhOpen,
		node:      f,
		localPath: localPath,
		flags:     int(cleanFlags),
	}
	fh.cond = sync.NewCond(&fh.mu)
	f.v.fdPool.Register(fh)
	// Immutable content (CAS blobs and the read-only lower checkout)
	// keeps the kernel page cache. An upper file can be replaced by a
	// rename (CPython regenerating a .pyc); the kernel must never serve
	// cached pages of the old file, pages aliased from a forgotten node,
	// or stale pages that its size/mtime heuristic did not invalidate.
	// Direct I/O bypasses the page cache, so every upper read faults to
	// the daemon's stable descriptor and returns one consistent file.
	if isUpper {
		return fh, fuse.FOPEN_DIRECT_IO, 0
	}
	return fh, fuse.FOPEN_KEEP_CACHE, 0
}

// path returns the node's current path relative to the mount root.
func (f *VirtualFileNode) path() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.relPath
}

func (f *VirtualFileNode) InvalidateDigest() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contentChangedLocked()
}

// contentChangedLocked clears provenance and advances the digest generation
// after a completed mutation. Must be called with f.mu held.
func (f *VirtualFileNode) contentChangedLocked() {
	f.digest = ""
	f.casBacked = false
	f.contentGen++
}

func (f *VirtualFileNode) physicalPath() string {
	relPath := f.path()
	if f.v.upperDir != "" {
		p := filepath.Join(f.v.upperDir, relPath)
		if _, err := os.Stat(p); err == nil {
			return p
		}
		if f.v.localLower != "" {
			p = filepath.Join(f.v.localLower, relPath)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	} else if f.v.localLower != "" {
		p := filepath.Join(f.v.localLower, relPath)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func (f *VirtualFileNode) computeDigest() (string, error) {
	t0 := time.Now()
	defer func() { f.v.metrics.Record("compute_digest", time.Since(t0), 0) }()
	p := f.physicalPath()
	if p == "" {
		return "", fmt.Errorf("file not found physically: %s", f.path())
	}

	file, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer file.Close()

	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fetchFromCAS returns the local path of the registered blob, fetching it
// from the remote CAS on a miss. A fetch failure is propagated. A digest-
// backed node must serve exactly the registered content, so there is no
// fallback to a same-size local file: its bytes could be stale, and a stat
// plus a separate reopen could not bind the check to the bytes served
// anyway, which would turn an availability error into wrong build input.
func (f *VirtualFileNode) fetchFromCAS(ctx context.Context, dig string, sizeBytes int64) (string, error) {
	if f.v.cas == nil {
		return "", fmt.Errorf("no CAS store configured")
	}
	return f.v.cas.FilePath(ctx, dig, sizeBytes)
}
