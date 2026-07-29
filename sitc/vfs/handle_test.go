// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

// newTestHandle opens a real file descriptor on a temp file and wraps it in
// a registered handle.
func newTestHandle(t *testing.T, v *VFS, name string, flags int) *VirtualFileHandle {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("content of "+name), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fd, err := syscall.Open(p, flags, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	fh := &VirtualFileHandle{
		v:         v,
		fd:        fd,
		state:     fhOpen,
		node:      &VirtualFileNode{v: v, relPath: name},
		localPath: p,
		flags:     flags,
	}
	fh.cond = sync.NewCond(&fh.mu)
	v.fdPool.Register(fh)
	t.Cleanup(func() { _ = fh.Release(t.Context()) })
	return fh
}

func TestFDPoolEviction(t *testing.T) {
	t.Parallel()
	v := New(Config{})
	v.fdPool.limit = 2

	var handles []*VirtualFileHandle
	for i := range 5 {
		handles = append(handles, newTestHandle(t, v, string(rune('a'+i)), syscall.O_RDONLY))
	}

	v.fdPool.mu.Lock()
	open := v.fdPool.openCount
	v.fdPool.mu.Unlock()
	if got, want := open, 2; got != want {
		t.Errorf("openCount after eviction = %d, want %d", got, want)
	}

	closed := 0
	for _, fh := range handles {
		fh.mu.Lock()
		if fh.state == fhClosed {
			if fh.fd != -1 {
				t.Errorf("closed handle still has fd %d", fh.fd)
			}
			closed++
		}
		fh.mu.Unlock()
	}
	if got, want := closed, 3; got != want {
		t.Errorf("closed handles = %d, want %d", got, want)
	}

	// An evicted handle must reopen lazily and serve reads.
	for _, fh := range handles {
		fd, err := fh.StartOp()
		if err != nil {
			t.Fatalf("StartOp: %v", err)
		}
		buf := make([]byte, 64)
		n, err := syscall.Pread(fd, buf, 0)
		if err != nil {
			t.Fatalf("Pread: %v", err)
		}
		if string(buf[:n]) != "content of "+fh.node.relPath {
			t.Errorf("read %q, want %q", buf[:n], "content of "+fh.node.relPath)
		}
		fh.EndOp()
	}
}

func TestFDPoolNeverEvictsWriteOrInFlight(t *testing.T) {
	t.Parallel()
	v := New(Config{})
	v.fdPool.limit = 1

	// A write handle and a handle with an operation in flight must survive
	// any amount of pressure.
	writeFH := newTestHandle(t, v, "writer", syscall.O_WRONLY)
	readFH := newTestHandle(t, v, "reader", syscall.O_RDONLY)
	if _, err := readFH.StartOp(); err != nil {
		t.Fatalf("StartOp: %v", err)
	}
	defer readFH.EndOp()

	for i := range 5 {
		newTestHandle(t, v, string(rune('a'+i)), syscall.O_RDONLY)
	}
	v.fdPool.TriggerEviction()

	writeFH.mu.Lock()
	if writeFH.state != fhOpen {
		t.Errorf("write handle was evicted")
	}
	writeFH.mu.Unlock()
	readFH.mu.Lock()
	if readFH.state != fhOpen {
		t.Errorf("in-flight read handle was evicted")
	}
	readFH.mu.Unlock()
}
