// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package vfs implements the FUSE filesystem of sitc-vfs: a three-layer
// union of a writable upper directory, an optional read-only local checkout
// and a virtual tree served from RBE CAS.
package vfs

import (
	"context"
	"io"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sync/singleflight"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/sitc/cas"
	"go.chromium.org/build/sitc/metrics"
)

// Well-known names inside the mount root.
const (
	// SocketName is the UNIX socket of the Cartfs gRPC server.
	SocketName = ".sitc.sock"
	// EndpointFileName is a virtual file containing the gRPC endpoint URI.
	EndpointFileName = ".sitc_endpoint"
	// MetricsFileName is a virtual file serving a metrics JSON snapshot.
	MetricsFileName = ".sitc_metrics.json"
)

// CacheConfig controls how long the kernel may cache dentries and
// attributes of this filesystem.
type CacheConfig struct {
	// EntryTimeout is the kernel cache time for positive dentries.
	// Registered files stay valid until invalidated via NotifyEntry.
	EntryTimeout time.Duration
	// NegativeTimeout is the kernel cache time for negative lookups.
	// Creating a file bumps the parent directory times, which drops them.
	NegativeTimeout time.Duration
	// FileAttrTimeout is the kernel cache time for file and symlink
	// attributes. Directory attributes are never cached (their Getattr
	// forces zero validity) because directory mtimes signal tree changes.
	FileAttrTimeout time.Duration
}

// DefaultCacheConfig is the production configuration: long kernel caching
// with explicit invalidation.
func DefaultCacheConfig() CacheConfig {
	return CacheConfig{
		EntryTimeout:    time.Hour,
		NegativeTimeout: time.Hour,
		FileAttrTimeout: time.Hour,
	}
}

// Config configures a VFS.
type Config struct {
	// UpperDir is the writable scratch directory. Empty makes the
	// filesystem read-only.
	UpperDir string
	// LocalLower is an optional read-only local checkout served below the
	// upper layer.
	LocalLower string
	// RootDigest is an optional CAS digest of the root Directory proto,
	// served as the bottom layer.
	RootDigest digest.Digest
	// CAS is the local blob store backed by the remote CAS.
	CAS *cas.Store
	// Owner is reported as the owner of all virtual nodes.
	Owner fuse.Owner
	// Metrics receives operation counters. Optional.
	Metrics *metrics.Metrics
	// Cache overrides the kernel cache configuration. Nil uses
	// DefaultCacheConfig.
	Cache *CacheConfig
}

// VFS is one instance of the filesystem. It owns all state shared between
// nodes: the tree lock, the fd pool, the CAS store and the metrics.
type VFS struct {
	upperDir   string
	localLower string
	cas        *cas.Store
	owner      fuse.Owner
	metrics    *metrics.Metrics
	cache      CacheConfig

	// treeMu synchronizes FUSE tree mutations (AddChild, RmChild).
	// Structural operations (creating or removing directories, renames,
	// kernel-side entry creation) hold it exclusively. RegisterFiles
	// injection into an already-existing directory holds it shared plus
	// the target directory's childMu, so concurrent registrations into
	// different directories do not serialize on one global lock.
	// It must never be held across kernel-visible calls such as
	// NotifyEntry or any access to the mount point itself. Node attribute
	// locks (VirtualDir.attrMu, VirtualFileNode.mu) and childMu may be
	// taken while holding treeMu, never the other way around.
	treeMu sync.RWMutex
	// digestGroup deduplicates concurrent digest computations per node and
	// content generation.
	digestGroup singleflight.Group
	fdPool      *FDPool

	// afterUpperSelect, when set, runs in Open after the upper layer has
	// been chosen but before the physical open. Tests use it to let an
	// ingest publish and remove the upper copy at exactly that point.
	afterUpperSelect func()

	root *VirtualDir
}

// New creates a VFS. The returned filesystem must be mounted via
// fs.Mount(mountpoint, v.Root(), opts).
func New(cfg Config) *VFS {
	m := cfg.Metrics
	if m == nil {
		m = metrics.New()
	}
	cache := DefaultCacheConfig()
	if cfg.Cache != nil {
		cache = *cfg.Cache
	}
	v := &VFS{
		upperDir:   cfg.UpperDir,
		localLower: cfg.LocalLower,
		cas:        cfg.CAS,
		owner:      cfg.Owner,
		metrics:    m,
		cache:      cache,
		fdPool: &FDPool{
			limit: 50000, // Safe limit, well below 131k
		},
	}
	now := time.Now()
	v.root = &VirtualDir{
		v: v,
		attr: fuse.Attr{
			Mode:      syscall.S_IFDIR | 0755 | 0222,
			Owner:     cfg.Owner,
			Mtime:     uint64(now.Unix()),
			Mtimensec: uint32(now.Nanosecond()),
			Ctime:     uint64(now.Unix()),
			Ctimensec: uint32(now.Nanosecond()),
			Nlink:     2,
		},
		digest:  cfg.RootDigest,
		relPath: "",
	}
	return v
}

// FSOptions returns the go-fuse options for mounting this filesystem with
// its cache configuration applied. mo carries the mount-specific options
// (fsname, debug flags and so on).
func (v *VFS) FSOptions(mo fuse.MountOptions) *fs.Options {
	entry := v.cache.EntryTimeout
	negative := v.cache.NegativeTimeout
	attr := v.cache.FileAttrTimeout
	return &fs.Options{
		EntryTimeout:    &entry,
		NegativeTimeout: &negative,
		AttrTimeout:     &attr,
		MountOptions:    mo,
		NullPermissions: true,
	}
}

// setEntryTimeouts applies the cache configuration to a lookup-style reply.
func (v *VFS) setEntryTimeouts(out *fuse.EntryOut) {
	out.SetEntryTimeout(v.cache.EntryTimeout)
	out.SetAttrTimeout(v.cache.FileAttrTimeout)
}

// Root returns the root node for mounting.
func (v *VFS) Root() *VirtualDir {
	return v.root
}

// UpperDir returns the writable upper directory, or empty if read-only.
func (v *VFS) UpperDir() string {
	return v.upperDir
}

// Metrics returns the metrics of this filesystem.
func (v *VFS) Metrics() *metrics.Metrics {
	return v.metrics
}

// FetchRootDirectory fetches the root Directory proto from CAS so the tree
// is usable right after mounting. Only valid with a RootDigest configured.
func (v *VFS) FetchRootDirectory(ctx context.Context) error {
	return v.root.fetchRemoteChildren(ctx)
}

// AddVirtualFile adds a read-only in-memory file directly under the root.
func (v *VFS) AddVirtualFile(ctx context.Context, name string, content []byte) {
	node := &InMemoryFileNode{
		content: content,
		owner:   v.owner,
		mtime:   time.Now(),
	}
	inode := v.root.NewPersistentInode(ctx, node, fs.StableAttr{Mode: syscall.S_IFREG})
	v.treeMu.Lock()
	v.root.AddChild(name, inode, true)
	v.treeMu.Unlock()
	// best-effort: before the first kernel lookup there is no dentry to
	// invalidate and NotifyEntry returns ENOENT.
	_ = v.root.NotifyEntry(name)
}

// AddMetricsFile adds a virtual file directly under the root that serves a
// JSON snapshot of the metrics on every open.
func (v *VFS) AddMetricsFile(ctx context.Context, name string) {
	node := &DynamicMetricsNode{
		v:     v,
		owner: v.owner,
	}
	inode := v.root.NewPersistentInode(ctx, node, fs.StableAttr{Mode: syscall.S_IFREG})
	v.treeMu.Lock()
	v.root.AddChild(name, inode, true)
	v.treeMu.Unlock()
	// best-effort: see AddVirtualFile.
	_ = v.root.NotifyEntry(name)
}

func copyFile(src, dest string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}

	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	// Creation modes are filtered through the daemon's process umask.
	// Restore the source mode on the open descriptor after writing so a
	// restrictive daemon umask cannot silently narrow copied-up files.
	if err := out.Chmod(mode); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
