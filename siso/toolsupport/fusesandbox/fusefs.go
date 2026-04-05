// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fusesandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// sandboxDevCounter generates unique device numbers for each sandbox.
// go-fuse's LoopbackRoot.idFromStat() uses the Dev field to compute
// StableAttr.Ino. If two sandboxes share the same Dev, inodes for the
// same underlying file get reused across sandboxes, breaking the
// parent chain and recording. A unique Dev per sandbox ensures each
// sandbox gets its own inode tree.
var sandboxDevCounter atomic.Uint64

// fuseOwner holds the UID/GID that all FUSE inodes report as their
// owner. This must match the UID/GID of the siso process so that the
// values are valid inside nsjail's user namespace.
var fuseOwner = fuse.Owner{
	Uid: uint32(os.Getuid()),
	Gid: uint32(os.Getgid()),
}

// PassthroughRoot is the root node of the recording FUSE filesystem.
// It manages per-action sandbox subdirectories, each of which is a
// passthrough view of the real workspace with file-open recording.
type PassthroughRoot struct {
	fs.Inode
	workspaceRoot string
	mu            sync.Mutex
	sandboxes     map[string]*sandboxEntry
}

type sandboxEntry struct {
	inode    *fs.Inode
	recorder *AccessRecorder
}

var _ = (fs.NodeGetattrer)((*PassthroughRoot)(nil))

func (r *PassthroughRoot) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = 0755
	out.Owner = fuseOwner
	return 0
}

// RegisterSandbox creates a new sandbox subdirectory under the FUSE
// mount that passthroughs to the real workspace, recording all file
// opens to the given recorder. Returns the on-disk path within the
// FUSE mount to use as the overlayfs lower directory or nsjail bind
// source.
func (r *PassthroughRoot) RegisterSandbox(sandboxID string, recorder *AccessRecorder, fuseMountpoint string) (string, error) {
	ctx := context.Background()

	var st syscall.Stat_t
	if err := syscall.Stat(r.workspaceRoot, &st); err != nil {
		return "", fmt.Errorf("stat workspace root %s: %w", r.workspaceRoot, err)
	}

	loopbackRoot := &fs.LoopbackRoot{
		Path: r.workspaceRoot,
		Dev:  st.Dev ^ sandboxDevCounter.Add(1),
		NewNode: func(rootData *fs.LoopbackRoot, parent *fs.Inode, name string, st *syscall.Stat_t) fs.InodeEmbedder {
			return &RecordingNode{
				LoopbackNode: fs.LoopbackNode{RootData: rootData},
				recorder:     recorder,
			}
		},
	}

	// Create the root node for this sandbox's loopback tree.
	rootNode := &RecordingNode{
		LoopbackNode: fs.LoopbackNode{RootData: loopbackRoot},
		recorder:     recorder,
	}
	loopbackRoot.RootNode = rootNode

	sandboxInode := r.EmbeddedInode().NewPersistentInode(ctx, rootNode, fs.StableAttr{Mode: syscall.S_IFDIR})

	r.mu.Lock()
	r.EmbeddedInode().AddChild(sandboxID, sandboxInode, true)
	r.sandboxes[sandboxID] = &sandboxEntry{inode: sandboxInode, recorder: recorder}
	r.mu.Unlock()

	return filepath.Join(fuseMountpoint, sandboxID), nil
}

// UnregisterSandbox removes the sandbox subdirectory.
func (r *PassthroughRoot) UnregisterSandbox(sandboxID string) {
	r.mu.Lock()
	if _, ok := r.sandboxes[sandboxID]; ok {
		r.EmbeddedInode().RmChild(sandboxID)
		delete(r.sandboxes, sandboxID)
	}
	r.mu.Unlock()
}

// RecordingNode wraps a LoopbackNode to intercept Open calls and
// record file accesses.
type RecordingNode struct {
	fs.LoopbackNode
	recorder *AccessRecorder
}

var _ = (fs.NodeOpener)((*RecordingNode)(nil))

func (n *RecordingNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if n.recorder != nil {
		n.recorder.Record(n.inputPath())
	}
	return n.LoopbackNode.Open(ctx, flags)
}

// inputPath returns the workspace-relative path for this node.
// This reimplements LoopbackNode.relativePath() using only exported
// APIs, since relativePath() is unexported.
func (n *RecordingNode) inputPath() string {
	var rootNode *fs.Inode
	if n.RootData.RootNode != nil {
		rootNode = n.RootData.RootNode.EmbeddedInode()
	} else {
		rootNode = n.Root()
	}
	return n.Path(rootNode)
}

// MountPassthroughFS mounts the recording passthrough FUSE filesystem
// at the given mountpoint. The returned PassthroughRoot can be used to
// register/unregister per-action sandboxes. Call server.Unmount() on
// shutdown.
func MountPassthroughFS(mountpoint, workspaceRoot string) (*PassthroughRoot, *fuse.Server, error) {
	root := &PassthroughRoot{
		workspaceRoot: workspaceRoot,
		sandboxes:     make(map[string]*sandboxEntry),
	}

	// Workspace files change during builds (outputs of one action are
	// inputs of another), so use short cache timeouts unlike kajiya's
	// 1-hour CAS cache.
	cacheTimeout := 1 * time.Second
	opts := &fs.Options{
		AttrTimeout:     &cacheTimeout,
		EntryTimeout:    &cacheTimeout,
		NegativeTimeout: &cacheTimeout,
		MountOptions: fuse.MountOptions{
			FsName: "siso-sandbox",
			Name:   "siso",
			// DirectMount uses syscall.Mount instead of fusermount,
			// avoiding the overhead of spawning a subprocess.
			DirectMount: true,
			// Don't cache symlinks — they can change during builds.
			EnableSymlinkCaching: false,
			// No extended attributes needed. Returning ENOSYS once
			// tells the kernel to skip all future xattr queries.
			DisableXAttrs: true,
			// Disable the splice zero-copy optimization for FUSE
			// reads. Each splice operation allocates two kernel
			// pipe buffers (~1 MB each); during a Chromium build
			// with many concurrent reads, the cumulative pipe
			// memory easily exceeds the per-user soft limit
			// (pipe-user-pages-soft, typically 64 MB), causing
			// "fcntl: operation not permitted" errors. The
			// writev fallback is negligibly slower for a build
			// system.
			DisableSplice: true,
			MaxWrite:      1 << 20,
			MaxReadAhead:  1 << 20,
			MaxBackground: 512,
		},
		NullPermissions: true,
	}

	server, err := fs.Mount(mountpoint, root, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("mount FUSE sandbox: %w", err)
	}

	return root, server, nil
}
