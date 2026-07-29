// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/hashigo/digest"
)

// TestSetattrMtimeNowIgnoresRawFields feeds Setattr a request with the
// NOW bits set and zero raw timestamp fields, as the FUSE protocol
// permits (go-fuse's GetMTime documents that the NOW bit governs). The
// handlers must use the current time, never the raw epoch value.
func TestSetattrMtimeNowIgnoresRawFields(t *testing.T) {
	t.Parallel()
	upper := t.TempDir()
	v := New(Config{UpperDir: upper})

	fileNode := v.newFileNode("f.txt", v.attrNow(syscall.S_IFREG|0644, 1, 1), "", 1, false)
	if err := os.WriteFile(filepath.Join(upper, "f.txt"), []byte("x"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	before := time.Now().Add(-5 * time.Second)
	var in fuse.SetAttrIn
	in.Valid = fuse.FATTR_MTIME | fuse.FATTR_MTIME_NOW | fuse.FATTR_ATIME | fuse.FATTR_ATIME_NOW
	// Mtime/Atime raw fields stay zero: the epoch.
	var out fuse.AttrOut
	if errno := fileNode.Setattr(t.Context(), nil, &in, &out); errno != 0 {
		t.Fatalf("Setattr(file): %v", errno)
	}
	if got := time.Unix(int64(out.Mtime), 0); got.Before(before) {
		t.Errorf("file mtime after MTIME_NOW = %v, want close to now", got)
	}
	if fi, err := os.Stat(filepath.Join(upper, "f.txt")); err != nil {
		t.Fatalf("Stat: %v", err)
	} else if fi.ModTime().Before(before) {
		t.Errorf("upper file mtime after MTIME_NOW = %v, want close to now", fi.ModTime())
	}

	dirNode := v.newDirNode("d", v.attrNow(syscall.S_IFDIR|0755, 0, 2), digest.Digest{})
	var dirOut fuse.AttrOut
	if errno := dirNode.Setattr(t.Context(), nil, &in, &dirOut); errno != 0 {
		t.Fatalf("Setattr(dir): %v", errno)
	}
	if got := time.Unix(int64(dirOut.Mtime), 0); got.Before(before) {
		t.Errorf("dir mtime after MTIME_NOW = %v, want close to now", got)
	}
}
