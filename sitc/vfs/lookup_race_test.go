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

	"golang.org/x/sys/unix"

	"go.chromium.org/build/sitc/vfs"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestLookupRegisterOverwriteRace races lookups against registrations for
// paths that also have a (stale) upper file. Whichever side instantiates
// the node first, the registered digest must win: a lookup must never
// overwrite a concurrent registration with a digest-less upper node.
func TestLookupRegisterOverwriteRace(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true})
	ctx := t.Context()

	content := []byte("registered output content")
	hash := seedBlob(t, m.MockDir, content)

	for i := range 300 {
		name := fmt.Sprintf("race_ow_%04d.o", i)
		// A stale upper file exists (same size, old bytes), not yet
		// instantiated in the tree.
		upperPath := filepath.Join(m.UpperDir, name)
		if err := os.WriteFile(upperPath, make([]byte, len(content)), 0644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		mountPath := filepath.Join(m.MountDir, name)

		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			var st unix.Stat_t
			_ = unix.Lstat(mountPath, &st)
		}()
		go func() {
			defer wg.Done()
			<-start
			res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{
				Path: name,
				Hash: hash,
				Size: int64(len(content)),
			}})
			if res[0].Err != nil {
				t.Errorf("RegisterFiles(%s): %v", name, res[0].Err)
			}
		}()
		close(start)
		wg.Wait()

		// After both are done, the node must carry the registered digest.
		buf := make([]byte, 128)
		n, err := unix.Getxattr(mountPath, "user.sha256", buf)
		if err != nil {
			t.Fatalf("Getxattr(%s): %v", name, err)
		}
		if got := string(buf[:n]); got != hash {
			t.Fatalf("iteration %d: digest = %q, want %q (registration overwritten)", i, got, hash)
		}
	}
}

// TestLookupRegisterNegativeRace races lookups against registrations for
// fresh names. After RegisterFiles has returned, the file must be visible:
// a raced lookup must not leave a stale negative dentry behind.
func TestLookupRegisterNegativeRace(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{MockCAS: true})
	ctx := t.Context()

	content := []byte("registered output content")
	hash := seedBlob(t, m.MockDir, content)

	for i := range 500 {
		name := fmt.Sprintf("race_neg_%04d.o", i)
		mountPath := filepath.Join(m.MountDir, name)

		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			var st unix.Stat_t
			for range 4 {
				_ = unix.Lstat(mountPath, &st)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{
				Path: name,
				Hash: hash,
				Size: int64(len(content)),
			}})
			if res[0].Err != nil {
				t.Errorf("RegisterFiles(%s): %v", name, res[0].Err)
			}
		}()
		close(start)
		wg.Wait()

		var st unix.Stat_t
		if err := unix.Lstat(mountPath, &st); err != nil {
			t.Fatalf("iteration %d: Lstat(%s) after registration: %v (stale negative dentry)", i, name, err)
		}
	}
}
