// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestConcurrentGetattrWriteRename hammers one file with concurrent stats,
// writes and renames. It exists to fail under the race detector when node
// attributes are mutated without their lock.
func TestConcurrentGetattrWriteRename(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	// A CAS-registered sibling forces the parent to be a VirtualDir with
	// virtual children, like a real build tree.
	if err := m.VFS.RegisterFile(t.Context(), "out/obj/sibling.o", "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false); err != nil {
		t.Fatalf("RegisterFile failed: %v", err)
	}

	dir := filepath.Join(mountDir, "out", "obj")
	fileA := filepath.Join(dir, "a.txt")
	fileB := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(fileA, []byte("start"), 0644); err != nil {
		t.Fatalf("Failed to create file: %v", err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	worker := func(fn func(i int)) {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					fn(i)
				}
			}
		})
	}

	// Writer: append to whichever name currently exists.
	worker(func(i int) {
		for _, p := range []string{fileA, fileB} {
			if f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0644); err == nil {
				_, _ = f.Write([]byte("x"))
				_ = f.Close()
			}
		}
	})
	// Statter: getattr both names and the parent directory.
	worker(func(i int) {
		_, _ = os.Stat(fileA)
		_, _ = os.Stat(fileB)
		_, _ = os.Stat(dir)
	})
	// Renamer: bounce the file between the two names.
	worker(func(i int) {
		_ = os.Rename(fileA, fileB)
		_ = os.Rename(fileB, fileA)
	})
	// Toucher: setattr (chtimes, chmod) on both names.
	worker(func(i int) {
		now := time.Now()
		_ = os.Chtimes(fileA, now, now)
		_ = os.Chmod(fileB, 0640)
	})
	// Deleter/creator: churn a second file in the same directory.
	worker(func(i int) {
		p := filepath.Join(dir, fmt.Sprintf("churn_%d.txt", i%4))
		if f, err := os.Create(p); err == nil {
			_ = f.Close()
		}
		_ = os.Remove(p)
	})

	time.Sleep(500 * time.Millisecond)
	close(stop)
	wg.Wait()
}
