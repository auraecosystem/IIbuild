// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"fmt"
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

func TestFUSERegisterFilesDeadlock(t *testing.T) {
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

	// 3. Mount FUSE programmatically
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
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatalf("Failed to create targetDir: %v", err)
	}

	// Goroutine 1: Concurrent background VFS mutation loop (triggers Create / Unlink / Lookup)
	stopReader := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		dummyFile := filepath.Join(targetDir, "dummy_writer.txt")
		for {
			select {
			case <-stopReader:
				return
			default:
				// This triggers heavy VFS mutations (Acquires exclusive kernel locks, sends FUSE requests)
				if f, err := os.Create(dummyFile); err == nil {
					_ = f.Close()
					_ = os.Remove(dummyFile)
				}
				time.Sleep(100 * time.Microsecond)
			}
		}
	}()

	// Goroutine 2: Concurrently trigger file injections (simulating RegisterFiles gRPC server side)
	doneChan := make(chan struct{})
	go func() {
		defer close(doneChan)
		ctx := t.Context()
		// Concurrently register 50 files to maximize chances of VFS lock collision
		for i := range 50 {
			fileName := fmt.Sprintf("dynamic_file_%d.txt", i)
			filePath := fmt.Sprintf("out/siso/lib/%s", fileName)

			// 🚀 FORCE NEGATIVE DENTRY CACHE!
			physicalPath := filepath.Join(targetDir, fileName)
			_, _ = os.Stat(physicalPath) // Stat while it doesn't exist!

			// Call injectFile directly (simulates gRPC call)
			_ = injectFile(ctx, rootNode, filePath, "deadbeef00000000000000000000000000000000", 10, "", nil, rootNode.owner)
		}
	}()

	// We wait for either successful completion or a 2-second timeout (VFS Deadlock!)
	select {
	case <-doneChan:
		// Clean up reader goroutine
		close(stopReader)
		<-readerDone
		t.Log("PASS: Dynamic file registration completed successfully without deadlocks!")
	case <-time.After(2 * time.Second):
		// Deadlock detected!
		t.Fatal("DEADLOCK DETECTED: injectFile / RegisterFiles gRPC call hung for more than 2 seconds due to kernel VFS lock cycles!")
	}
}

func TestFUSESymlink(t *testing.T) {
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

	// 3. Mount FUSE programmatically
	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	// Allow mount to settle
	time.Sleep(50 * time.Millisecond)

	// 4. TEST ACTION: Create a symlink inside FUSE mount
	linkPath := filepath.Join(mountDir, "link.txt")
	target := "target_file.txt"
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("Failed to create symlink via FUSE: %v", err)
	}

	// 5. TEST ACTION: Readlink via FUSE and verify target
	gotTarget, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("Failed to readlink via FUSE: %v", err)
	}
	if gotTarget != target {
		t.Errorf("Readlink returned %q, want %q", gotTarget, target)
	}

	// 6. TEST ACTION: Lstat the symlink via FUSE and verify attributes
	fi, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("Failed to lstat symlink via FUSE: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("File mode is %v, expected symlink", fi.Mode())
	}

	// 7. TEST ACTION: Verify that the symlink physically exists in upperDir
	upperLinkPath := filepath.Join(upperDir, "link.txt")
	physicalTarget, err := os.Readlink(upperLinkPath)
	if err != nil {
		t.Fatalf("Failed to read physical symlink in upperDir: %v", err)
	}
	if physicalTarget != target {
		t.Errorf("Physical symlink points to %q, want %q", physicalTarget, target)
	}
}

func TestFUSEDynamicFileSetattr(t *testing.T) {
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

	// 3. Mount FUSE programmatically
	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	// Allow mount to settle
	time.Sleep(50 * time.Millisecond)

	// 4. TEST ACTION: Inject a virtual file (backed by CAS) dynamically
	filePath := "out/siso/obj/base/dynamic_file.txt"
	err = injectFile(t.Context(), rootNode, filePath, "deadbeef00000000000000000000000000000000", 10, "", nil, rootNode.owner)
	if err != nil {
		t.Fatalf("Failed to inject file: %v", err)
	}

	// 5. TEST ACTION: Call Chtimes (updates mtime) on the injected file via FUSE mount
	injectedMountPath := filepath.Join(mountDir, filePath)
	newMtime := time.Now().Add(-5 * time.Hour)
	if err := os.Chtimes(injectedMountPath, newMtime, newMtime); err != nil {
		t.Fatalf("Chtimes failed on dynamically injected file: %v (Expected success, but got error)", err)
	}

	// 6. TEST ACTION: Stat the file to verify the new mtime was correctly updated in memory
	fi, err := os.Stat(injectedMountPath)
	if err != nil {
		t.Fatalf("Failed to stat injected file: %v", err)
	}

	// Compare times ignoring sub-second differences due to FUSE timestamp rounding
	if fi.ModTime().Unix() != newMtime.Unix() {
		t.Errorf("ModTime is %v, want %v", fi.ModTime(), newMtime)
	}
}

func TestFUSESymlinkFromUpper(t *testing.T) {
	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()

	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)

	// 2. Pre-create a physical target file in upperDir
	targetFile := "target.txt"
	upperTargetErr := os.WriteFile(filepath.Join(upperDir, targetFile), []byte("target content"), 0644)
	if upperTargetErr != nil {
		t.Fatalf("Failed to create physical target: %v", upperTargetErr)
	}

	// 3. Pre-create a physical symlink in upperDir pointing to the target
	linkFile := "link.txt"
	upperLinkErr := os.Symlink(targetFile, filepath.Join(upperDir, linkFile))
	if upperLinkErr != nil {
		t.Fatalf("Failed to create physical symlink: %v", upperLinkErr)
	}

	// 4. Initialize VirtualDir FUSE root node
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

	// 5. Mount FUSE programmatically
	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	// Allow mount to settle
	time.Sleep(50 * time.Millisecond)

	// 6. TEST ACTION: Lstat the symlink via FUSE and verify it is a symlink
	linkMountPath := filepath.Join(mountDir, linkFile)
	fi, err := os.Lstat(linkMountPath)
	if err != nil {
		t.Fatalf("Failed to lstat symlink via FUSE: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("File mode is %v, expected symlink", fi.Mode())
	}

	// 7. TEST ACTION: Readlink via FUSE and verify target
	gotTarget, err := os.Readlink(linkMountPath)
	if err != nil {
		t.Fatalf("Failed to readlink via FUSE: %v", err)
	}
	if gotTarget != targetFile {
		t.Errorf("Readlink returned %q, want %q", gotTarget, targetFile)
	}

	// 8. TEST ACTION: Read the symlink via FUSE (should follow to target)
	content, err := os.ReadFile(linkMountPath)
	if err != nil {
		t.Fatalf("Failed to read symlink content via FUSE: %v", err)
	}
	if string(content) != "target content" {
		t.Errorf("Read content %q, want %q", string(content), "target content")
	}
}

func TestFUSEReadFileFromUpper(t *testing.T) {
	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()

	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)

	// 2. Pre-create a physical file in upperDir
	filePath := "file.txt"
	content := []byte("hello upper")
	err := os.WriteFile(filepath.Join(upperDir, filePath), content, 0644)
	if err != nil {
		t.Fatalf("Failed to create physical file in upper: %v", err)
	}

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
			DisableSplice: true,
		},
	}

	// 4. Mount FUSE programmatically
	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	// Allow mount to settle
	time.Sleep(50 * time.Millisecond)

	// 5. TEST ACTION: Read the file via FUSE
	gotContent, err := os.ReadFile(filepath.Join(mountDir, filePath))
	if err != nil {
		t.Fatalf("Failed to read file via FUSE: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}
}
