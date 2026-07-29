// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/hanwen/go-fuse/v2/fs"
)

// TestReopenAcrossRenameServesOriginal reproduces the torn-pyc read at the
// handle layer. A reader opens a file and reads part of it; the fd pool
// evicts the backing descriptor; a rewrite replaces the file via
// write-temp-then-rename (how CPython regenerates a .pyc); the reader
// reads the rest. An open descriptor must keep serving the file it was
// opened on (POSIX), so the second read must not come from the new file.
func TestReopenAcrossRenameServesOriginal(t *testing.T) {
	dir := t.TempDir()
	v := New(Config{UpperDir: dir})
	v.fdPool.limit = 0 // evict every idle read fd immediately

	oldContent := bytes.Repeat([]byte("A"), 40000)
	newContent := bytes.Repeat([]byte("B"), 40000)
	upperPath := filepath.Join(dir, "mod.pyc")
	if err := os.WriteFile(upperPath, oldContent, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	node := v.newFileNode("mod.pyc", v.attrNow(syscall.S_IFREG|0644, uint64(len(oldContent)), 1), "", int64(len(oldContent)), false)
	fhAny, _, errno := node.Open(t.Context(), syscall.O_RDONLY)
	if errno != 0 {
		t.Fatalf("Open: %v", errno)
	}
	fh := fhAny.(*VirtualFileHandle)
	defer fh.Release(t.Context())

	head := make([]byte, 8000)
	if _, errno := fh.Read(t.Context(), head, 0); errno != 0 {
		t.Fatalf("Read head: %v", errno)
	}
	// The read completed, so refCount is back to 0: force the eviction
	// the fd pool would do under fd pressure in a real build.
	v.fdPool.TriggerEviction()

	// Replace the file the way CPython regenerates a .pyc.
	tmp := filepath.Join(dir, "mod.pyc.tmp")
	if err := os.WriteFile(tmp, newContent, 0644); err != nil {
		t.Fatalf("WriteFile tmp: %v", err)
	}
	if err := os.Rename(tmp, upperPath); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	tail := make([]byte, 8000)
	res, errno := fh.Read(t.Context(), tail, 8000)
	if errno != 0 {
		t.Fatalf("Read tail: %v", errno)
	}
	got, _ := res.Bytes(tail)
	if !bytes.Equal(got, oldContent[8000:16000]) {
		t.Errorf("torn read: the reopened descriptor served new-file content (%q...), the open fd must still refer to the original file", got[:8])
	}
}

var _ fs.FileHandle = (*VirtualFileHandle)(nil)
