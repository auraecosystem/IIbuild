// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package vfstest mounts a sitc-vfs filesystem for tests.
package vfstest

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/hashigo/digest"
	"go.chromium.org/build/siso/reapi"

	"go.chromium.org/build/sitc/cas"
	"go.chromium.org/build/sitc/metrics"
	"go.chromium.org/build/sitc/vfs"
)

// Options configures Mount.
type Options struct {
	// EnableSplice enables zero-copy splice; most tests disable it for
	// stability, matching the production mount options.
	EnableSplice bool
	// REAPI is the CAS client for the mounted tree, usually a reapitest fake.
	REAPI *reapi.Client
	// RootDigest makes the root directory serve a remote CAS tree.
	RootDigest digest.Digest
	// NoUpper mounts without an upper directory (read-only union).
	NoUpper bool
	// MockCAS makes the blob store fall back to a local mock directory
	// (blobs stored as plain files named by hash) instead of REAPI.
	// Benchmarks use it because reapitest needs a *testing.T.
	MockCAS bool
	// Cache overrides the kernel cache configuration. Benchmarks that
	// measure the FUSE lookup path set all timeouts to zero so every stat
	// reaches the daemon instead of the kernel dentry cache.
	Cache *vfs.CacheConfig
}

// M is a mounted sitc-vfs instance for tests.
type M struct {
	VFS      *vfs.VFS
	Store    *cas.Store
	Metrics  *metrics.Metrics
	Server   *fuse.Server
	UpperDir string
	LowerDir string
	MountDir string
	CASRoot  string
	MockDir  string
}

// Mount builds the standard three-layer test setup (upper, lower and an
// optional remote tree) and mounts it. The mount is unmounted via t.Cleanup,
// retrying while the mount point is still busy.
func Mount(t testing.TB, opts Options) *M {
	t.Helper()
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skipf("skipping: /dev/fuse not available: %v", err)
	}

	tmpDir := t.TempDir()
	m := &M{
		UpperDir: filepath.Join(tmpDir, "upper"),
		LowerDir: filepath.Join(tmpDir, "lower"),
		MountDir: filepath.Join(tmpDir, "mount"),
		CASRoot:  filepath.Join(tmpDir, "cas"),
	}
	dirs := []string{m.UpperDir, m.LowerDir, m.MountDir, m.CASRoot}
	if opts.MockCAS {
		m.MockDir = filepath.Join(tmpDir, "mock")
		dirs = append(dirs, m.MockDir)
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatalf("Failed to create %s: %v", d, err)
		}
	}
	upperDir := m.UpperDir
	if opts.NoUpper {
		upperDir = ""
	}

	m.Metrics = metrics.New()
	m.Store = cas.NewStore(m.CASRoot, m.MockDir, opts.REAPI, m.Metrics)
	m.VFS = vfs.New(vfs.Config{
		UpperDir:   upperDir,
		LocalLower: m.LowerDir,
		RootDigest: opts.RootDigest,
		CAS:        m.Store,
		Owner:      fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		Metrics:    m.Metrics,
		Cache:      opts.Cache,
	})

	fsOpts := m.VFS.FSOptions(fuse.MountOptions{
		DisableSplice:      !opts.EnableSplice,
		DisableReadDirPlus: true,
	})

	server, err := fs.Mount(m.MountDir, m.VFS.Root(), fsOpts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	m.Server = server
	t.Cleanup(func() {
		for i := 0; ; i++ {
			err := server.Unmount()
			if err == nil || i >= 10 {
				if err != nil {
					t.Logf("unmount %s: %v", m.MountDir, err)
				}
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	if err := server.WaitMount(); err != nil {
		t.Fatalf("Failed to wait for FUSE mount: %v", err)
	}
	return m
}
