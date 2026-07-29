// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

type missingUpperDir struct {
	path string
	mode uint32
}

// ensureUpperDirLocked materializes d and its missing ancestors with their
// union-visible modes. Existing upper directories are left untouched.
// The caller must hold d.v.treeMu exclusively.
func (d *VirtualDir) ensureUpperDirLocked() syscall.Errno {
	var missing []missingUpperDir
	for current := d; ; {
		current.attrMu.Lock()
		relPath := current.relPath
		mode := current.attr.Mode & 07777
		current.attrMu.Unlock()
		if relPath == "" {
			break
		}

		upperPath := filepath.Join(d.v.upperDir, relPath)
		info, err := os.Lstat(upperPath)
		if err == nil {
			if !info.IsDir() {
				return syscall.ENOTDIR
			}
			break
		}
		if !os.IsNotExist(err) {
			return toErrno(err)
		}
		missing = append(missing, missingUpperDir{path: upperPath, mode: mode})

		_, parent := current.Parent()
		if parent == nil {
			return syscall.EIO
		}
		parentDir, ok := parent.Operations().(*VirtualDir)
		if !ok {
			return syscall.ENOTDIR
		}
		current = parentDir
	}

	// Create the full chain with owner access before applying restrictive
	// modes. This permits descendants beneath a traverse-only directory.
	var created []missingUpperDir
	for _, entry := range slices.Backward(missing) {
		if err := syscall.Mkdir(entry.path, 0700); err != nil {
			if !errors.Is(err, syscall.EEXIST) {
				return toErrno(err)
			}
			info, statErr := os.Lstat(entry.path)
			if statErr != nil {
				return toErrno(statErr)
			}
			if !info.IsDir() {
				return syscall.ENOTDIR
			}
			continue
		}
		created = append(created, entry)
	}

	// Apply modes leaf-to-root so restrictive ancestors cannot block chmod
	// of their descendants.
	for _, entry := range slices.Backward(created) {
		if err := syscall.Chmod(entry.path, entry.mode&07777); err != nil {
			return toErrno(err)
		}
	}
	return 0
}

// ensureUpperParent materializes the upper parent of f. It must be called
// without f.mu because treeMu is the outer lock.
func (f *VirtualFileNode) ensureUpperParent() syscall.Errno {
	f.mu.Lock()
	upperParent := filepath.Join(f.v.upperDir, filepath.Dir(f.relPath))
	f.mu.Unlock()
	info, err := os.Lstat(upperParent)
	if err == nil {
		if info.IsDir() {
			return 0
		}
		return syscall.ENOTDIR
	}
	if !os.IsNotExist(err) {
		return toErrno(err)
	}

	f.v.treeMu.Lock()
	defer f.v.treeMu.Unlock()

	_, parent := f.Parent()
	if parent == nil {
		return syscall.EIO
	}
	parentDir, ok := parent.Operations().(*VirtualDir)
	if !ok {
		return syscall.ENOTDIR
	}
	return parentDir.ensureUpperDirLocked()
}
