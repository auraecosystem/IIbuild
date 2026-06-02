// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

func TestFUSEUnionRenameEviction(t *testing.T) {
	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()

	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)

	// 2. Pre-populate lower physical checkout
	_ = os.WriteFile(filepath.Join(lowerDir, "base.txt"), []byte("base_content"), 0644)

	// 3. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:      fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:    "",
		localLower: lowerDir,
		upperDir:   upperDir,
	}

	opts := &fs.Options{
		NullPermissions: true,
		MountOptions: fuse.MountOptions{
			Debug:         false,
			DisableSplice: true, // Disable zero-copy splice for test stability
		},
	}

	// 4. Mount FUSE programmatically in background
	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE programmatically: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	// 5. TEST ACTION: Write to a temporary file (atomic style!)
	tempFilePath := filepath.Join(mountDir, "build.ninja.tmp")
	content := []byte("ninja_syntax_version = 1.7.2")

	f, err := os.OpenFile(tempFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to create temporary file: %v", err)
	}
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write temporary file: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Failed to close temporary file: %v", err)
	}

	// 6. TEST ACTION: Atomically rename the file to build.ninja!
	targetPath := filepath.Join(mountDir, "build.ninja")

	// 🚀 FORCE-INJECT KERNEL NEGATIVE CACHE!
	// Stat the target path before it exists, forcing the Linux kernel VFS
	// to cache a negative entry ('non-existent') record in memory!
	if _, err := os.Stat(targetPath); err == nil || !os.IsNotExist(err) {
		t.Fatalf("Target file build.ninja should not exist before rename!")
	}
	if err := os.Rename(tempFilePath, targetPath); err != nil {
		t.Fatalf("Failed to rename file: %v", err)
	}

	// 7. TEST ACTION: Verify that build.ninja is visible and readable immediately!
	if _, err := os.Stat(targetPath); err != nil {
		t.Fatalf("STALE Eviction Regression: build.ninja does not exist inside FUSE mount! %v", err)
	}

	readBytes, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("Failed to read build.ninja: %v", err)
	}
	if string(readBytes) != string(content) {
		t.Errorf("Expected content %q, got %q", content, readBytes)
	}

	// 8. Verify that directory listings include the file
	entries, err := os.ReadDir(mountDir)
	if err != nil {
		t.Fatalf("Failed to read directory mountDir: %v", err)
	}
	found := false
	for _, entry := range entries {
		if entry.Name() == "build.ninja" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("build.ninja is physically missing from directory listing!")
	}
}

func TestFUSERenameOpenDescriptorSync(t *testing.T) {
	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()

	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)

	// 2. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:      fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:    "",
		localLower: lowerDir,
		upperDir:   upperDir,
	}

	opts := &fs.Options{
		NullPermissions: true,
		MountOptions: fuse.MountOptions{
			Debug:         false,
			DisableSplice: true,
		},
	}

	// 3. Mount FUSE programmatically in background
	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	// 4. Create a temporary file and OPEN it
	tempFilePath := filepath.Join(mountDir, "build.ninja.tmp")
	targetPath := filepath.Join(mountDir, "build.ninja")

	// 🚀 FORCE-INJECT KERNEL NEGATIVE CACHE!
	// Stat the target path before it exists, forcing the Linux kernel VFS
	// to cache a negative entry ('non-existent') record in memory!
	if _, err := os.Stat(targetPath); err == nil || !os.IsNotExist(err) {
		t.Fatalf("Target file build.ninja should not exist before rename!")
	}

	// Open active read/write descriptor
	f, err := os.OpenFile(tempFilePath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open temp file: %v", err)
	}
	defer f.Close()

	// Write first chunk
	chunk1 := []byte("ninja_syntax_version = 1.7.2\n")
	if _, err := f.Write(chunk1); err != nil {
		t.Fatalf("Failed to write chunk1: %v", err)
	}

	// 5. Rename temporary file while the descriptor is ACTIVE
	if err := os.Rename(tempFilePath, targetPath); err != nil {
		t.Fatalf("Failed to rename active temp file: %v", err)
	}

	// 6. Write second chunk to the active descriptor AFTER rename!
	chunk2 := []byte("build base: phony\n")
	if _, err := f.Write(chunk2); err != nil {
		t.Fatalf("Failed to write chunk2 to descriptor after rename: %v", err)
	}

	// Close descriptor to flush all bytes to SSD
	if err := f.Close(); err != nil {
		t.Fatalf("Failed to close active descriptor: %v", err)
	}

	// 7. Assert: Check that the renamed target contains the complete, successfully flushed bytes!
	if _, err := os.Stat(targetPath); err != nil {
		t.Fatalf("Flushed target file is missing inside FUSE mount after open descriptor sync! %v", err)
	}

	readBytes, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("Failed to read target build.ninja: %v", err)
	}

	expectedContent := append(chunk1, chunk2...)
	if string(readBytes) != string(expectedContent) {
		t.Errorf("Open Descriptor Sync Failure: expected content %q, got %q", expectedContent, readBytes)
	}
}

func TestFUSEGNGenSisoNinja(t *testing.T) {
	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()

	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)

	// 2. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:      fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:    "",
		localLower: lowerDir,
		upperDir:   upperDir,
	}

	cacheTimeout := 1 * time.Hour
	opts := &fs.Options{
		AttrTimeout:     &cacheTimeout,
		EntryTimeout:    &cacheTimeout,
		NullPermissions: true,
		MountOptions: fuse.MountOptions{
			Debug:         false,
			DisableSplice: true,
		},
	}

	// 3. Mount FUSE programmatically in background
	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	// Allow mount to settle
	time.Sleep(50 * time.Millisecond)

	targetDir := filepath.Join(mountDir, "out", "siso")
	targetPath := filepath.Join(targetDir, "build.ninja")

	// Pre-create the directory out/siso
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatalf("Failed to mkdir out/siso: %v", err)
	}

	// Simulate Siso/Ninja checking for build.ninja (should fail with ENOENT, cached as negative lookup in out/siso)
	if _, err := os.Stat(targetPath); err == nil || !os.IsNotExist(err) {
		t.Fatalf("Target file should not exist yet: %v", err)
	}

	// 3. Create out/siso/build.ninja.tmp
	tempFilePath := filepath.Join(targetDir, "build.ninja.tmp")
	content := []byte("ninja_syntax_version = 1.7.2\n")
	f, err := os.OpenFile(tempFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open temp file: %v", err)
	}
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write to temp file: %v", err)
	}
	_ = f.Close()

	// 4. Rename out/siso/build.ninja.tmp to out/siso/build.ninja
	if err := os.Rename(tempFilePath, targetPath); err != nil {
		t.Fatalf("Failed to rename to build.ninja: %v", err)
	}

	// Simulate Siso loading build.ninja
	if _, err := os.Stat(targetPath); err != nil {
		t.Fatalf("STALE Eviction Regression: build.ninja does not exist inside FUSE mount! %v", err)
	}

	readBytes, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("Failed to read build.ninja: %v", err)
	}
	if string(readBytes) != string(content) {
		t.Errorf("Expected content %q, got %q", content, readBytes)
	}
}

func TestFUSEDirectoryRenameVisibility(t *testing.T) {
	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()

	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)

	// 2. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:      fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:    "",
		localLower: lowerDir,
		upperDir:   upperDir,
	}

	cacheTimeout := 1 * time.Hour
	opts := &fs.Options{
		AttrTimeout:     &cacheTimeout,
		EntryTimeout:    &cacheTimeout,
		NullPermissions: true,
		MountOptions: fuse.MountOptions{
			Debug:         false,
			DisableSplice: true,
		},
	}

	// 3. Mount FUSE programmatically in background
	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	// Allow mount to settle
	time.Sleep(50 * time.Millisecond)

	targetDir := filepath.Join(mountDir, "out", "siso", "lib")
	tempArchiveDir := filepath.Join(targetDir, ".temp-archive")

	// Pre-create the directories: out/siso/lib and out/siso/lib/.temp-archive
	if err := os.MkdirAll(tempArchiveDir, 0755); err != nil {
		t.Fatalf("Failed to create tempArchiveDir: %v", err)
	}

	// Create the temporary file tmp.a inside .temp-archive
	tempFilePath := filepath.Join(tempArchiveDir, "tmp.a")
	content := []byte("rust_crate_binary_bytes")
	if err := os.WriteFile(tempFilePath, content, 0644); err != nil {
		t.Fatalf("Failed to write tmp.a: %v", err)
	}

	// 🚀 FORCE KERNEL TO CACHE empty listing of parent directory 'lib'!
	// We list 'lib' before the rename. It should contain only '.temp-archive' (or we just trigger readdir).
	entriesBefore, err := os.ReadDir(targetDir)
	if err != nil {
		t.Fatalf("Failed to ReadDir targetDir: %v", err)
	}

	// Verify it doesn't contain our target libproc.rlib yet
	for _, entry := range entriesBefore {
		if entry.Name() == "libproc.rlib" {
			t.Fatalf("libproc.rlib should not be present in directory listing yet!")
		}
	}

	// 4. Rename across directories: .temp-archive/tmp.a to lib/libproc.rlib
	targetPath := filepath.Join(targetDir, "libproc.rlib")
	if err := os.Rename(tempFilePath, targetPath); err != nil {
		t.Fatalf("Failed to rename file across directories: %v", err)
	}

	// Remove the temporary archive directory
	if err := os.Remove(tempArchiveDir); err != nil {
		t.Fatalf("Failed to rmdir temp-archive: %v", err)
	}

	// 5. FORCE KERNEL TO RE-READ the parent directory listing!
	// We read the directory 'lib' again. If caching is stale, it will NOT return 'libproc.rlib'!
	entriesAfter, err := os.ReadDir(targetDir)
	if err != nil {
		t.Fatalf("Failed to ReadDir targetDir after rename: %v", err)
	}

	found := false
	var foundNames []string
	for _, entry := range entriesAfter {
		foundNames = append(foundNames, entry.Name())
		if entry.Name() == "libproc.rlib" {
			found = true
		}
	}

	if !found {
		t.Fatalf("STALE directory listing: libproc.rlib is missing from ReadDir listing of %q! Found entries: %v", targetDir, foundNames)
	}
}
