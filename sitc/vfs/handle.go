// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"context"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/sitc/internal/logf"
)

// FDPool caps the number of physical file descriptors held by open file
// handles. When the cap is exceeded it closes idle read-only descriptors;
// their handles reopen lazily on the next operation. Lock order is pool,
// then handle: never take p.mu while holding a handle lock.
type FDPool struct {
	mu        sync.Mutex
	handles   []*VirtualFileHandle
	limit     int
	openCount int // open descriptors across all handles, protected by mu
}

func (p *FDPool) Register(fh *VirtualFileHandle) {
	p.mu.Lock()
	p.handles = append(p.handles, fh)
	p.openCount++
	p.mu.Unlock()
	p.TriggerEviction()
}

// RegisterDeferred adds a handle that starts without an open descriptor;
// the fd materializes on first use via StartOp's lazy re-open.
func (p *FDPool) RegisterDeferred(fh *VirtualFileHandle) {
	p.mu.Lock()
	p.handles = append(p.handles, fh)
	p.mu.Unlock()
}

// noteOpened records a lazy re-open. Must not be called with a handle lock
// held.
func (p *FDPool) noteOpened() {
	p.mu.Lock()
	p.openCount++
	p.mu.Unlock()
}

// noteClosed records a descriptor closed outside of eviction. Must not be
// called with a handle lock held.
func (p *FDPool) noteClosed() {
	p.mu.Lock()
	p.openCount--
	p.mu.Unlock()
}

func (p *FDPool) Unregister(fh *VirtualFileHandle) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, h := range p.handles {
		if h == fh {
			copy(p.handles[i:], p.handles[i+1:])
			p.handles[len(p.handles)-1] = nil
			p.handles = p.handles[:len(p.handles)-1]
			break
		}
	}
}

func (p *FDPool) TriggerEviction() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.openCount <= p.limit {
		return
	}

	toEvict := p.openCount - p.limit
	evicted := 0
	for _, h := range p.handles {
		if evicted >= toEvict {
			break
		}
		h.mu.Lock()
		isWrite := (h.flags&syscall.O_ACCMODE) == syscall.O_WRONLY || (h.flags&syscall.O_ACCMODE) == syscall.O_RDWR
		// Upper-backed handles are never evicted: their file can be
		// renamed over, so a reopen by path would serve a different
		// file (the torn-pyc bug). CAS and lower content is immutable.
		if h.state == fhOpen && h.refCount == 0 && !isWrite && !h.upperBacked() {
			logf.Debugf("VFS: Evicting fd %d for %q", h.fd, h.node.path())
			_ = syscall.Close(h.fd)
			h.fd = -1
			h.state = fhClosed
			evicted++
			p.openCount--
		}
		h.mu.Unlock()
	}
}

type FHState int

const (
	fhClosed FHState = iota
	fhOpening
	fhOpen
)

// VirtualFileHandle wraps a file descriptor and its in-memory FUSE node.
type VirtualFileHandle struct {
	v         *VFS
	mu        sync.Mutex
	cond      *sync.Cond // initialized with mu
	fd        int        // protected by mu, -1 when closed
	state     FHState    // protected by mu
	refCount  int        // protected by mu, number of active syscalls
	node      *VirtualFileNode
	localPath string
	flags     int
}

// upperBacked reports whether the handle reads from the writable upper
// layer, where the file at localPath can be replaced by a rename. CAS and
// lower-layer paths hold immutable content (content-addressed blobs and a
// read-only checkout), so reopening them by path is always safe.
func (fh *VirtualFileHandle) upperBacked() bool {
	return fh.v.upperDir != "" && strings.HasPrefix(fh.localPath, fh.v.upperDir)
}

func (fh *VirtualFileHandle) StartOp() (int, error) {
	fh.mu.Lock()
	for fh.state == fhOpening {
		fh.cond.Wait()
	}

	if fh.state == fhOpen {
		fh.refCount++
		fd := fh.fd
		fh.mu.Unlock()
		return fd, nil
	}

	// state is fhClosed
	fh.state = fhOpening
	fh.mu.Unlock() // Release lock during blocking syscall

	logf.Debugf("VFS: Lazy re-open for %q (flags: %d)", fh.node.path(), fh.flags)
	newFD, serr := syscall.Open(fh.localPath, fh.flags, 0)

	fh.mu.Lock()
	if serr != nil {
		logf.Warnf("VFS: Lazy re-open failed for %q: %v", fh.node.path(), serr)
		fh.state = fhClosed
		fh.cond.Broadcast()
		fh.mu.Unlock()
		return -1, serr
	}
	fh.fd = newFD
	fh.state = fhOpen
	fh.refCount++
	fh.cond.Broadcast()
	fh.mu.Unlock()
	fh.v.fdPool.noteOpened()
	fh.v.fdPool.TriggerEviction()
	return newFD, nil
}

func (fh *VirtualFileHandle) EndOp() {
	fh.mu.Lock()
	defer fh.mu.Unlock()
	fh.refCount--
}

var _ = (fs.FileReader)((*VirtualFileHandle)(nil))
var _ = (fs.FileReleaser)((*VirtualFileHandle)(nil))

func (fh *VirtualFileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	t0 := time.Now()
	var bytesRead int
	defer func() { fh.v.metrics.Record("read", time.Since(t0), int64(bytesRead)) }()

	fd, err := fh.StartOp()
	if err != nil {
		return nil, toErrno(err)
	}
	defer fh.EndOp()

	n, serr := syscall.Pread(fd, dest, off)
	if serr != nil {
		logf.Warnf("FUSE: Read Pread syscall failed on fd %d (off: %d): %v", fd, off, serr)
		return nil, toErrno(serr)
	}
	bytesRead = n
	return fuse.ReadResultData(dest[:n]), 0
}

func (fh *VirtualFileHandle) Release(ctx context.Context) syscall.Errno {
	fh.v.fdPool.Unregister(fh)

	fh.mu.Lock()
	for fh.state == fhOpening {
		fh.cond.Wait()
	}
	closed := false
	if fh.state == fhOpen {
		fd := fh.fd
		if fh.node != nil {
			logf.Debugf("FUSE: Release called on %q (fd: %d)", fh.node.path(), fd)
		} else {
			logf.Debugf("FUSE: Release called on unknown node (fd: %d)", fd)
		}
		_ = syscall.Close(fd)
		fh.fd = -1
		fh.state = fhClosed
		fh.cond.Broadcast()
		closed = true
	}
	fh.mu.Unlock()
	if closed {
		fh.v.fdPool.noteClosed()
	}
	return 0
}
