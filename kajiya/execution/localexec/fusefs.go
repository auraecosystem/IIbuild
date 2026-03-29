// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/execution/model"
)

// fuseOwner holds the UID/GID that all FUSE inodes report as their owner.
// This must be the UID/GID of the process that runs Kajiya, so that the
// values are valid inside nsjail's user namespace (which maps only this
// UID/GID). If the inodes report UID/GID 0, overlayfs copy-up fails with
// EOVERFLOW because notify_change() rejects UIDs that are unmapped in the
// mount's user namespace.
var fuseOwner = fuse.Owner{
	Uid: uint32(os.Getuid()),
	Gid: uint32(os.Getgid()),
}

// CASRoot is the root node of the FUSE filesystem that serves CAS files.
// It dynamically presents per-action sandbox subtrees. Each sandbox is
// registered as a persistent inode child, with the entire input tree built
// from persistent inodes at registration time.
type CASRoot struct {
	fs.Inode
	mu        sync.Mutex
	sandboxes map[string]*fs.Inode
}

var _ = (fs.NodeGetattrer)((*CASRoot)(nil))

func (r *CASRoot) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr.Mode = 0755
	out.Attr.Owner = fuseOwner
	return 0
}

// RegisterSandbox creates a virtual directory tree under the FUSE mount
// for the given InputTrie. File contents are served directly from CAS on
// demand. Returns the on-disk path within the FUSE mount to use as the
// overlayfs lower directory.
func (r *CASRoot) RegisterSandbox(sandboxID string, trie *model.DirectoryTrie, cas *blobstore.ContentAddressableStorage, fuseMountpoint string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	ctx := context.Background()

	// Map from trie path to inode for building the tree.
	inodes := map[string]*fs.Inode{}

	var sandboxInode *fs.Inode
	var walkErr error

	trie.Root().Walk(func(k []byte, dir *model.KajiyaDirectory) bool {
		path := string(k) // e.g. ".//" or "./src/"

		if sandboxInode == nil {
			// First entry is always the root directory.
			sandboxInode = r.EmbeddedInode().NewPersistentInode(ctx, &casDir{
				attr: dirAttr(dir),
			}, fs.StableAttr{Mode: syscall.S_IFDIR})
			inodes[path] = sandboxInode
		}

		dirInode, ok := inodes[path]
		if !ok {
			walkErr = fmt.Errorf("parent inode not found for path %q", path)
			return true
		}

		// Update attrs if the inode was pre-created by a parent's Dirs list
		// with default attributes.
		if dirOps, ok := dirInode.Operations().(*casDir); ok {
			dirOps.attr = dirAttr(dir)
		}

		// Add files.
		for _, f := range dir.Files {
			fileInode := dirInode.NewPersistentInode(ctx, &casFile{
				casPath: cas.Path(f.Digest),
				attr: fuse.Attr{
					Mode:      uint32(f.UnixMode),
					Size:      uint64(f.Digest.Size),
					Owner:     fuseOwner,
					Mtime:     uint64(f.Mtime.Unix()),
					Mtimensec: uint32(f.Mtime.Nanosecond()),
				},
			}, fs.StableAttr{Mode: syscall.S_IFREG})
			dirInode.AddChild(f.Name, fileInode, true)
		}

		// Add symlinks.
		for _, sl := range dir.Symlinks {
			slInode := dirInode.NewPersistentInode(ctx, &casSymlink{
				target: sl.Target,
			}, fs.StableAttr{Mode: syscall.S_IFLNK})
			dirInode.AddChild(sl.Name, slInode, true)
		}

		// Create subdirectory inodes. Their attributes will be updated when
		// the trie walk visits them (parent directories are always visited
		// before children due to lexicographic ordering with trailing slashes).
		// Child keys must match trie key construction: filepath.Join(parent, name) + "/".
		// Reuse existing children that may have been created by createOutputInodes
		// from an ancestor entry, to avoid destroying output parent directory chains.
		parentName := strings.TrimSuffix(path, "/")
		for _, sd := range dir.Dirs {
			childKey := filepath.Join(parentName, sd) + "/"
			if existing := dirInode.GetChild(sd); existing != nil {
				inodes[childKey] = existing
			} else {
				childInode := dirInode.NewPersistentInode(ctx, &casDir{}, fs.StableAttr{Mode: syscall.S_IFDIR})
				dirInode.AddChild(sd, childInode, true)
				inodes[childKey] = childInode
			}
		}

		// Create output parent directories so overlayfs can redirect writes
		// to them. This mirrors the CreateOutputDirectories logic in merkle.go.
		if err := createOutputInodes(ctx, dirInode, dir); err != nil {
			walkErr = err
			return true
		}

		return false
	})

	if walkErr != nil {
		return "", walkErr
	}

	if sandboxInode == nil {
		return "", fmt.Errorf("empty input trie")
	}

	r.EmbeddedInode().AddChild(sandboxID, sandboxInode, true)
	r.sandboxes[sandboxID] = sandboxInode

	return filepath.Join(fuseMountpoint, sandboxID), nil
}

// UnregisterSandbox removes the virtual directory tree for the given sandbox.
func (r *CASRoot) UnregisterSandbox(sandboxID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if inode, ok := r.sandboxes[sandboxID]; ok {
		forgetRecursive(inode)
		r.EmbeddedInode().RmChild(sandboxID)
		delete(r.sandboxes, sandboxID)
	}
}

// forgetRecursive removes all persistent children from the inode tree.
func forgetRecursive(inode *fs.Inode) {
	for name, child := range inode.Children() {
		forgetRecursive(child)
		inode.RmChild(name)
	}
}

// createOutputInodes creates parent directory inodes for all outputs declared
// in the given KajiyaDirectory. This mirrors CreateOutputDirectories in merkle.go
// but creates persistent FUSE inodes instead of real directories.
func createOutputInodes(ctx context.Context, dirInode *fs.Inode, dir *model.KajiyaDirectory) error {
	seen := map[string]bool{".": true}
	for _, output := range dir.Outputs {
		outputDir := filepath.Dir(output.Name)
		if _, ok := seen[outputDir]; ok {
			continue
		}
		parts := strings.Split(outputDir, "/")
		current := dirInode
		dirName := ""
		for _, part := range parts {
			dirName = filepath.Join(dirName, part)
			if _, ok := seen[dirName]; ok {
				if child := current.GetChild(part); child != nil {
					current = child
				}
				continue
			}
			// Reuse existing child if it was already created (e.g. as an input dir).
			if child := current.GetChild(part); child != nil {
				current = child
			} else {
				childInode := current.NewPersistentInode(ctx, &casDir{
					attr: fuse.Attr{Mode: 0755, Owner: fuseOwner},
				}, fs.StableAttr{Mode: syscall.S_IFDIR})
				current.AddChild(part, childInode, true)
				current = childInode
			}
			seen[dirName] = true
		}
	}
	return nil
}

func dirAttr(dir *model.KajiyaDirectory) fuse.Attr {
	// Always include write permission for all users. The FUSE filesystem
	// serves as the lower layer of an overlayfs, so all writes are redirected
	// to the upper layer. Without write permission on lower-layer directories,
	// the kernel denies file creation before overlayfs can redirect the write.
	attr := fuse.Attr{
		Mode:  uint32(dir.UnixMode) | 0222,
		Owner: fuseOwner,
	}
	if !dir.Mtime.IsZero() {
		attr.Mtime = uint64(dir.Mtime.Unix())
		attr.Mtimensec = uint32(dir.Mtime.Nanosecond())
	}
	return attr
}

// casDir is a virtual directory node in the FUSE filesystem.
type casDir struct {
	fs.Inode
	attr fuse.Attr
}

var _ = (fs.NodeGetattrer)((*casDir)(nil))

func (d *casDir) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr = d.attr
	return 0
}

// casFile is a virtual file node backed by a CAS blob. File contents are
// served on demand by opening the CAS file and using splice for zero-copy
// reads.
type casFile struct {
	fs.Inode
	casPath string
	attr    fuse.Attr
}

var _ = (fs.NodeGetattrer)((*casFile)(nil))
var _ = (fs.NodeOpener)((*casFile)(nil))

func (f *casFile) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr = f.attr
	return 0
}

func (f *casFile) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	fd, err := syscall.Open(f.casPath, syscall.O_RDONLY, 0)
	if err != nil {
		return nil, 0, fs.ToErrno(err)
	}
	// FOPEN_KEEP_CACHE tells the kernel to keep the page cache between opens.
	// CAS files are immutable, so this is always safe and avoids re-reading
	// files that are shared across actions.
	return &casFileHandle{fd: fd}, fuse.FOPEN_KEEP_CACHE, 0
}

// casFileHandle wraps a raw file descriptor for zero-copy reads from CAS.
type casFileHandle struct {
	fd int
}

var _ = (fs.FileReader)((*casFileHandle)(nil))
var _ = (fs.FileReleaser)((*casFileHandle)(nil))

func (fh *casFileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	return fuse.ReadResultFd(uintptr(fh.fd), off, len(dest)), 0
}

func (fh *casFileHandle) Release(ctx context.Context) syscall.Errno {
	syscall.Close(fh.fd)
	return 0
}

// casSymlink is a virtual symlink node.
type casSymlink struct {
	fs.Inode
	target string
}

var _ = (fs.NodeReadlinker)((*casSymlink)(nil))
var _ = (fs.NodeGetattrer)((*casSymlink)(nil))

func (s *casSymlink) Readlink(ctx context.Context) ([]byte, syscall.Errno) {
	return []byte(s.target), 0
}

func (s *casSymlink) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr.Mode = 0777
	return 0
}

// MountCASFS mounts the CAS-backed FUSE filesystem at the given mountpoint.
// The returned server must be unmounted via server.Unmount() on shutdown.
func MountCASFS(mountpoint string) (*CASRoot, *fuse.Server, error) {
	root := &CASRoot{
		sandboxes: make(map[string]*fs.Inode),
	}

	sec := time.Second
	opts := &fs.Options{
		AttrTimeout:  &sec,
		EntryTimeout: &sec,
		MountOptions: fuse.MountOptions{
			FsName: "kajiya-cas",
			Name:   "kajiya",
		},
		NullPermissions: true,
	}

	server, err := fs.Mount(mountpoint, root, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("mount CAS FUSE filesystem: %w", err)
	}

	return root, server, nil
}
