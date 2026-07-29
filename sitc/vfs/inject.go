// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/sitc/internal/logf"
)

// FileRegistration describes one file to register into the virtual tree.
type FileRegistration struct {
	Path         string
	Hash         string
	Size         int64
	IsExecutable bool
}

// RegisterResult is the per-file outcome of RegisterFiles.
type RegisterResult struct {
	Reg FileRegistration
	// Injected is true when the tree changed for this registration: the
	// file was newly added, or an existing node was updated to a new
	// digest, size or mode. False when the node already matched.
	Injected bool
	Err      error
}

// RegisterFiles registers files as virtual CAS-backed nodes. Registrations
// are grouped by parent directory so the tree lock is taken once per
// directory. The kernel dentry cache is invalidated for every newly
// injected file.
func (v *VFS) RegisterFiles(ctx context.Context, regs []FileRegistration) []RegisterResult {
	start := time.Now()
	var totalInjectTime time.Duration
	var totalLockWait time.Duration

	results := make([]RegisterResult, len(regs))
	type indexedReg struct {
		idx int
		reg FileRegistration
	}

	// Group by parent directory
	groups := make(map[string][]indexedReg)
	for i, reg := range regs {
		reg.Path = strings.TrimPrefix(filepath.Clean(reg.Path), "/")
		results[i].Reg = reg
		// The path is joined to the workspace root later, so it must stay
		// inside it: no "..", no absolute path, not empty.
		if reg.Path == "." || !filepath.IsLocal(reg.Path) {
			results[i].Err = fmt.Errorf("invalid registration path %q: must be relative and stay inside the workspace", reg.Path)
			continue
		}
		// The store is SHA-256 only and derives 64-hex sharded paths. A
		// malformed hash could never be fetched, and an empty one would
		// build a CAS-backed node with no digest that nothing can resolve.
		if !isSHA256Hex(reg.Hash) {
			results[i].Err = fmt.Errorf("invalid registration hash %q for %q: want a 64-character lowercase SHA-256 hex string", reg.Hash, reg.Path)
			continue
		}
		groups[filepath.Dir(reg.Path)] = append(groups[filepath.Dir(reg.Path)], indexedReg{idx: i, reg: reg})
	}

	for dir, group := range groups {
		t0 := time.Now()
		tLock0 := time.Now()

		injectGroup := func(parentNode *VirtualDir) ([]indexedReg, []*VirtualFileNode) {
			parentNode.childMu.Lock()
			defer parentNode.childMu.Unlock()
			var injected []indexedReg
			var updated []*VirtualFileNode
			for _, ir := range group {
				fileName := filepath.Base(ir.reg.Path)
				changed, updatedNode, err := v.injectFileLocked(ctx, parentNode, fileName, ir.reg)
				if err != nil {
					results[ir.idx].Err = err
					continue
				}
				if changed {
					results[ir.idx].Injected = true
					injected = append(injected, ir)
					if updatedNode != nil {
						updated = append(updated, updatedNode)
					}
				}
			}
			return injected, updated
		}

		// Fast path: the parent directory chain already exists, so no
		// structural change is needed. A shared treeMu plus the parent's
		// childMu lets registrations into different directories proceed
		// concurrently.
		var injected []indexedReg
		var updated []*VirtualFileNode
		var created []createdDir
		var parentNode *VirtualDir
		v.treeMu.RLock()
		if node, ok := v.root.resolveDirNodeReadOnly(dir); ok {
			totalLockWait += time.Since(tLock0)
			parentNode = node
			injected, updated = injectGroup(parentNode)
			v.treeMu.RUnlock()
		} else {
			// Slow path: intermediate directories must be created, which
			// needs the tree exclusively.
			v.treeMu.RUnlock()
			v.treeMu.Lock()
			totalLockWait += time.Since(tLock0)
			node, createdDirs, err := v.root.resolveDirNodeLocked(ctx, dir)
			if err != nil {
				v.treeMu.Unlock()
				totalInjectTime += time.Since(t0)
				logf.Warnf("gRPC: Failed to resolve dir %s: %v", dir, err)
				for _, ir := range group {
					results[ir.idx].Err = err
				}
				continue
			}
			parentNode = node
			created = createdDirs
			injected, updated = injectGroup(parentNode)
			v.treeMu.Unlock()
		}
		totalInjectTime += time.Since(t0)

		// Invalidate the kernel dentries of freshly created path
		// components (outside the tree lock): a cached negative lookup
		// for a parent would hide the whole registered subtree.
		for _, cd := range created {
			switch errno := cd.parent.NotifyEntry(cd.name); errno {
			case 0, syscall.ENOENT:
			default:
				logf.Warnf("FUSE: NotifyEntry failed for new dir %s: %v", cd.name, errno)
			}
		}

		// Post-injection processing outside the tree lock.
		if len(injected) > 0 {
			// Update parent directory ctime/mtime (once per directory)
			parentNode.touchCMtimeNow()

			for _, ir := range injected {
				fileName := filepath.Base(ir.reg.Path)
				switch errno := parentNode.NotifyEntry(fileName); errno {
				case 0:
				case syscall.ENOENT:
					// The kernel has no dentry for this name yet;
					// nothing to invalidate.
				default:
					logf.Warnf("FUSE: NotifyEntry failed for child %s: %v", fileName, errno)
				}
			}

			// Updated nodes keep their kernel inode, so cached pages of
			// the old content must be dropped as well.
			for _, node := range updated {
				switch errno := node.NotifyContent(0, -1); errno {
				case 0, syscall.ENOENT:
				default:
					logf.Warnf("FUSE: NotifyContent failed for %s: %v", node.relPath, errno)
				}
			}
		}
	}

	logf.Debugf("gRPC: RegisterFiles took %v for %d files (inject=%v, lock_wait=%v)",
		time.Since(start), len(regs), totalInjectTime, totalLockWait)
	return results
}

// isSHA256Hex reports whether s is a 64-character lowercase hex string.
func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// RegisterFile registers a single file. See RegisterFiles.
func (v *VFS) RegisterFile(ctx context.Context, path, digestHash string, size int64, isExecutable bool) error {
	res := v.RegisterFiles(ctx, []FileRegistration{{
		Path:         path,
		Hash:         digestHash,
		Size:         size,
		IsExecutable: isExecutable,
	}})
	return res[0].Err
}

// injectFileLocked dynamically registers a virtual file inside parent node.
// If a file node already exists at that name, it is updated in place to the
// new digest, size and mode; updatedNode is set so the caller can drop the
// kernel's cached pages. changed is false when nothing had to change.
// Must be called with treeMu held!
func (v *VFS) injectFileLocked(ctx context.Context, parentNode *VirtualDir, fileName string, reg FileRegistration) (changed bool, updatedNode *VirtualFileNode, err error) {
	filePerm := uint32(0644)
	if reg.IsExecutable {
		filePerm = 0755
	}

	if child := parentNode.GetChild(fileName); child != nil {
		fileNode, ok := child.Operations().(*VirtualFileNode)
		if !ok {
			return false, nil, fmt.Errorf("path %q already exists and is not a regular file", reg.Path)
		}
		if !fileNode.updateRegistration(v.attrNow(syscall.S_IFREG|filePerm, uint64(reg.Size), 1), reg.Hash, reg.Size) {
			return false, nil, nil // Same digest, size and mode: nothing to do.
		}
		logf.Debugf("FUSE: Updated registered file /%s via gRPC (Digest: %.8s, Size: %d)", reg.Path, reg.Hash, reg.Size)
		return true, fileNode, nil
	}

	fileNode := v.newFileNode(reg.Path, v.attrNow(syscall.S_IFREG|filePerm, uint64(reg.Size), 1), reg.Hash, reg.Size, true)
	parentNode.addChildLocked(ctx, fileName, fileNode, syscall.S_IFREG)
	logf.Debugf("FUSE: Dynamically registered file /%s via gRPC (Digest: %.8s, Size: %d)", reg.Path, reg.Hash, reg.Size)
	return true, nil, nil
}

// updateRegistration applies a re-registration to an existing file node and
// reports whether anything changed. The file times are preserved: siso
// pins output mtimes with an explicit chtimes after registration and
// records them in its state file, so a self-bumped mtime here would
// invalidate that state and turn the next null build into a mass rebuild.
// Only ctime follows the metadata change.
func (f *VirtualFileNode) updateRegistration(attr fuse.Attr, digestHash string, size int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Provenance is part of the comparison: a local file whose Getxattr
	// already computed the same digest still needs to become CAS-backed, or
	// a later read would keep serving the upper/lower bytes instead of the
	// registered CAS content.
	if f.casBacked && f.digest == digestHash && f.sizeBytes == size && f.attr.Mode == attr.Mode {
		return false
	}
	f.attr.Mode = attr.Mode
	f.attr.Size = attr.Size
	f.attr.Ctime = attr.Ctime
	f.attr.Ctimensec = attr.Ctimensec
	f.digest = digestHash
	f.sizeBytes = size
	f.casBacked = true
	f.contentGen++
	return true
}

// resolveDirNodeLocked traverses the VFS tree to find the directory node.
// It creates missing VirtualDir nodes along the path if they don't exist.
// Must be called with treeMu held!
// resolveDirNodeReadOnly resolves dirPath without mutating the tree. ok is
// false when any component is missing, so the caller must fall back to
// resolveDirNodeLocked under an exclusive treeMu. Requires treeMu held at
// least shared.
func (d *VirtualDir) resolveDirNodeReadOnly(dirPath string) (*VirtualDir, bool) {
	cleanPath := filepath.Clean(dirPath)
	cleanPath = strings.TrimPrefix(cleanPath, "/")
	if cleanPath == "." || cleanPath == "/" || cleanPath == "" {
		return d, true
	}
	currInode := &d.Inode
	for part := range strings.SplitSeq(cleanPath, "/") {
		child := currInode.GetChild(part)
		if child == nil {
			return nil, false
		}
		currInode = child
	}
	dirNode, ok := currInode.Operations().(*VirtualDir)
	return dirNode, ok
}

// createdDir names a path component resolveDirNodeLocked freshly created;
// the caller must invalidate the kernel dentry for it (a cached negative
// lookup would otherwise hide the whole new subtree).
type createdDir struct {
	parent *fs.Inode
	name   string
}

func (d *VirtualDir) resolveDirNodeLocked(ctx context.Context, dirPath string) (*VirtualDir, []createdDir, error) {
	cleanPath := filepath.Clean(dirPath)
	cleanPath = strings.TrimPrefix(cleanPath, "/")
	if cleanPath == "." || cleanPath == "/" || cleanPath == "" {
		return d, nil, nil
	}
	parts := strings.Split(cleanPath, "/")
	currInode := &d.Inode

	var created []createdDir
	for i, part := range parts {
		child := currInode.GetChild(part)
		if child == nil {
			relPath := strings.Join(parts[:i+1], "/")
			// A component that exists as a remote directory keeps its
			// digest, or the new node would shadow the remote children.
			var remoteDigest digest.Digest
			if parentDir, ok := currInode.Operations().(*VirtualDir); ok {
				remoteDigest = parentDir.remoteDirDigest(ctx, part, relPath)
			}
			dirNode := d.v.newDirNode(relPath,
				d.v.attrNow(syscall.S_IFDIR|0755|0222, 0, 2), remoteDigest)
			child = currInode.NewPersistentInode(ctx, dirNode, fs.StableAttr{Mode: syscall.S_IFDIR})
			currInode.AddChild(part, child, true)
			created = append(created, createdDir{parent: currInode, name: part})
		}
		currInode = child
	}

	dirNode, ok := currInode.Operations().(*VirtualDir)
	if !ok {
		return nil, nil, fmt.Errorf("node is not a directory: %s", dirPath)
	}
	return dirNode, created, nil
}
