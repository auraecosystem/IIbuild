// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/reapitest"
	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"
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
			_ = injectFile(ctx, rootNode, filePath, "deadbeef00000000000000000000000000000000", 10, "", nil, rootNode.owner, false)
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
	err = injectFile(t.Context(), rootNode, filePath, "deadbeef00000000000000000000000000000000", 10, "", nil, rootNode.owner, false)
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

func TestFUSEWriteAndReadDirect(t *testing.T) {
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
			DisableSplice: false, // Enable splice for this test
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

	// 4. TEST ACTION: Create file directly (like siso_output)
	filePath := filepath.Join(mountDir, "siso_output")
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output: %v", err)
	}
	content := []byte("siso output log content\n")
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write to siso_output: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Failed to close siso_output: %v", err)
	}

	// 5. TEST ACTION: Read the file via os.ReadFile
	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output via os.ReadFile: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

	// 6. TEST ACTION: Read the file via cat command (to see if it fails with Operation not supported)
	cmd := exec.Command("cat", filePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Failed to run cat on siso_output: %v, output: %s", err, out)
	}
	if string(out) != string(content) {
		t.Errorf("cat output expected %q, got %q", content, out)
	}
}

func TestFUSERemoveAndCreate(t *testing.T) {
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

	filePath := filepath.Join(mountDir, "siso_output")

	// First creation
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output first time: %v", err)
	}
	if _, err := f.Write([]byte("first run\n")); err != nil {
		t.Fatalf("Failed to write first time: %v", err)
	}
	_ = f.Close()

	// Remove (simulating gn clean or log rotation)
	if err := os.Remove(filePath); err != nil {
		t.Fatalf("Failed to remove siso_output: %v", err)
	}

	// Second creation
	f, err = os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output second time: %v", err)
	}
	content := []byte("second run output\n")
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write second time: %v", err)
	}
	_ = f.Close()

	// Read back
	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

	// Cat
	cmd := exec.Command("cat", filePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cat failed: %v, output: %s", err, out)
	}
	if string(out) != string(content) {
		t.Errorf("cat output expected %q, got %q", content, out)
	}
}

func TestFUSERenameNonExistent(t *testing.T) {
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

	// Rename non-existent file
	err = os.Rename(filepath.Join(mountDir, "non_existent"), filepath.Join(mountDir, "dest"))
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	// check error is ENOENT
	if !os.IsNotExist(err) {
		t.Errorf("Expected IsNotExist error, got %v", err)
	}
}

func TestFUSERotateFiles(t *testing.T) {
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

	filePath := filepath.Join(mountDir, "siso_output")
	filePath0 := filepath.Join(mountDir, "siso_output.0")
	filePath1 := filepath.Join(mountDir, "siso_output.1")

	// Run 1
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output run 1: %v", err)
	}
	if _, err := f.Write([]byte("run 1\n")); err != nil {
		t.Fatalf("Failed to write run 1: %v", err)
	}
	_ = f.Close()

	// Rotate 1: siso_output -> siso_output.0
	if err := os.Rename(filePath, filePath0); err != nil {
		t.Fatalf("Failed to rotate 1: %v", err)
	}

	// Run 2
	f, err = os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output run 2: %v", err)
	}
	if _, err := f.Write([]byte("run 2\n")); err != nil {
		t.Fatalf("Failed to write run 2: %v", err)
	}
	_ = f.Close()

	// Rotate 2: siso_output.0 -> siso_output.1, siso_output -> siso_output.0
	if err := os.Rename(filePath0, filePath1); err != nil {
		t.Fatalf("Failed to rotate 2 (0->1): %v", err)
	}
	if err := os.Rename(filePath, filePath0); err != nil {
		t.Fatalf("Failed to rotate 2 (file->0): %v", err)
	}

	// Run 3
	f, err = os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output run 3: %v", err)
	}
	if _, err := f.Write([]byte("run 3\n")); err != nil {
		t.Fatalf("Failed to write run 3: %v", err)
	}
	_ = f.Close()

	// Verify content
	verifyContent := func(path string, expected string) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("Failed to read %s: %v", filepath.Base(path), err)
		}
		if string(got) != expected {
			t.Errorf("%s expected %q, got %q", filepath.Base(path), expected, string(got))
		}

		// Cat
		cmd := exec.Command("cat", path)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cat %s failed: %v, output: %s", filepath.Base(path), err, out)
		}
		if string(out) != expected {
			t.Errorf("cat %s output expected %q, got %q", filepath.Base(path), expected, string(out))
		}
	}

	verifyContent(filePath, "run 3\n")
	verifyContent(filePath0, "run 2\n")
	verifyContent(filePath1, "run 1\n")
}

func TestFUSERotateFilesFirstRun(t *testing.T) {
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

	filePath := filepath.Join(mountDir, "siso_output")
	filePath0 := filepath.Join(mountDir, "siso_output.0")

	// 1. Try to rename when it doesn't exist (should fail with ENOENT)
	err = os.Rename(filePath, filePath0)
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !os.IsNotExist(err) {
		t.Errorf("Expected IsNotExist error, got %v", err)
	}

	// 2. Create it
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output: %v", err)
	}
	content := []byte("first run content\n")
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write: %v", err)
	}
	_ = f.Close()

	// 3. Read it
	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

	// 4. Cat
	cmd := exec.Command("cat", filePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cat failed: %v, output: %s", err, out)
	}
	if string(out) != string(content) {
		t.Errorf("cat output expected %q, got %q", content, out)
	}
}

func TestFUSECreateRemoveRenameCreate(t *testing.T) {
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

	filePath := filepath.Join(mountDir, "siso_output")
	filePath0 := filepath.Join(mountDir, "siso_output.0")

	// 1. Create filePath
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output first time: %v", err)
	}
	if _, err := f.Write([]byte("first run content\n")); err != nil {
		t.Fatalf("Failed to write first time: %v", err)
	}
	_ = f.Close()

	// 2. Remove filePath (simulating gn clean)
	if err := os.Remove(filePath); err != nil {
		t.Fatalf("Failed to remove siso_output: %v", err)
	}

	// 3. Rename filePath to filePath0 (rotateFiles on second run, filePath doesn't exist now)
	err = os.Rename(filePath, filePath0)
	if err == nil {
		t.Fatal("Expected error renaming non-existent file, got nil")
	}
	if !os.IsNotExist(err) {
		t.Errorf("Expected IsNotExist error, got %v", err)
	}

	// 4. Create filePath again
	f, err = os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output second time: %v", err)
	}
	content := []byte("second run content\n")
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write second time: %v", err)
	}
	_ = f.Close()

	// 5. Read it back
	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

	// 6. Cat it
	cmd := exec.Command("cat", filePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cat failed: %v, output: %s", err, out)
	}
	if string(out) != string(content) {
		t.Errorf("cat output expected %q, got %q", content, out)
	}
}

func TestFUSECreateRemoveRenameCreateWithRegisterFiles(t *testing.T) {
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

	// 4. Call injectFile to simulate RegisterFiles for a sibling file.
	// This forces "out/siso" to become a VirtualDir node in FUSE memory!
	siblingPath := "out/siso/obj/base/foo.o"
	err = injectFile(t.Context(), rootNode, siblingPath, "deadbeef00000000000000000000000000000000", 10, "", nil, rootNode.owner, false)
	if err != nil {
		t.Fatalf("Failed to inject sibling file: %v", err)
	}

	filePath := filepath.Join(mountDir, "out", "siso", "siso_output")
	filePath0 := filepath.Join(mountDir, "out", "siso", "siso_output.0")

	// 5. Create filePath first time
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output first time: %v", err)
	}
	if _, err := f.Write([]byte("first run content\n")); err != nil {
		t.Fatalf("Failed to write first time: %v", err)
	}
	_ = f.Close()

	// 6. Remove filePath (simulating gn clean)
	if err := os.Remove(filePath); err != nil {
		t.Fatalf("Failed to remove siso_output: %v", err)
	}

	// 7. Rename filePath to filePath0 (rotateFiles on second run, filePath doesn't exist now)
	err = os.Rename(filePath, filePath0)
	if err == nil {
		t.Fatal("Expected error renaming non-existent file, got nil")
	}
	if !os.IsNotExist(err) {
		t.Errorf("Expected IsNotExist error, got %v", err)
	}

	// 8. Create filePath again
	f, err = os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output second time: %v", err)
	}
	content := []byte("second run content\n")
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write second time: %v", err)
	}
	_ = f.Close()

	// 9. Read it back
	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

	// 10. Cat it
	cmd := exec.Command("cat", filePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cat failed: %v, output: %s", err, out)
	}
	if string(out) != string(content) {
		t.Errorf("cat output expected %q, got %q", content, out)
	}
}

func TestToErrno(t *testing.T) {
	// Test standard OS error
	osErr := os.ErrNotExist
	if errno := toErrno(osErr); errno != syscall.ENOENT {
		t.Errorf("Expected toErrno(os.ErrNotExist) = ENOENT, got %v", errno)
	}

	// Test gRPC status error (raw)
	grpcErr := status.Error(codes.PermissionDenied, "permission denied")
	if errno := toErrno(grpcErr); errno != syscall.EACCES {
		t.Errorf("Expected toErrno(PermissionDenied) = EACCES, got %v", errno)
	}

	// Test wrapped gRPC status error
	wrappedErr := fmt.Errorf("failed to fetch: %w", grpcErr)
	if errno := toErrno(wrappedErr); errno != syscall.EACCES {
		t.Errorf("Expected toErrno(wrapped PermissionDenied) = EACCES, got %v", errno)
	}

	// Test NotFound mapping
	notFoundErr := status.Error(codes.NotFound, "not found")
	if errno := toErrno(notFoundErr); errno != syscall.ENOENT {
		t.Errorf("Expected toErrno(NotFound) = ENOENT, got %v", errno)
	}

	// Test nil
	if errno := toErrno(nil); errno != 0 {
		t.Errorf("Expected toErrno(nil) = 0, got %v", errno)
	}
}

func TestFUSEOpenTruncateCASFetchFailure(t *testing.T) {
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

	// 4. Register a virtual file that has a digest but no reapiClient (so downloading will fail)
	filePath := "out/siso/obj/base/module.pcm.d"
	err = injectFile(t.Context(), rootNode, filePath, "deadbeef00000000000000000000000000000000", 10, tmpDir, nil, rootNode.owner, false)
	if err != nil {
		t.Fatalf("Failed to inject virtual file: %v", err)
	}

	fullFilePath := filepath.Join(mountDir, filePath)

	// 5. Try to open it for writing with O_TRUNC
	f, err := os.OpenFile(fullFilePath, os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open file for writing with O_TRUNC: %v", err)
	}
	_ = f.Close()
}

func TestFUSESetattrVirtualAndPhysicalSync(t *testing.T) {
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

	// 4. Register a virtual file (physically non-existent)
	filePath := "out/siso/obj/base/libtest.rlib"
	err = injectFile(t.Context(), rootNode, filePath, "deadbeef00000000000000000000000000000000", 10, tmpDir, nil, rootNode.owner, false)
	if err != nil {
		t.Fatalf("Failed to inject virtual file: %v", err)
	}

	fullFilePath := filepath.Join(mountDir, filePath)
	upperFilePath := filepath.Join(upperDir, filePath)

	// 5. Try to update its mtime using os.Chtimes (should succeed for virtual files in FUSE memory!)
	targetMtime := time.Unix(1700000000, 544045400) // With nanosecond precision!
	err = os.Chtimes(fullFilePath, targetMtime, targetMtime)
	if err != nil {
		t.Fatalf("os.Chtimes failed on virtual file: %v", err)
	}

	// 6. Read back via FUSE and verify in-memory mtime matches exactly (with nanosecond precision)
	info, err := os.Stat(fullFilePath)
	if err != nil {
		t.Fatalf("os.Stat failed on virtual FUSE file: %v", err)
	}
	if info.ModTime().Unix() != targetMtime.Unix() || info.ModTime().Nanosecond() != targetMtime.Nanosecond() {
		t.Errorf("Virtual FUSE file mtime mismatch. Expected %v, got %v", targetMtime, info.ModTime())
	}

	// 7. Write to FUSE file physically to create it in upperDir
	f, err := os.OpenFile(fullFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open/create file: %v", err)
	}
	if _, err := f.Write([]byte("some compilation outputs")); err != nil {
		t.Fatalf("Failed to write: %v", err)
	}
	_ = f.Close()

	// 8. Call os.Chtimes on the created physical FUSE file
	newMtime := time.Unix(1800000000, 999000000)
	err = os.Chtimes(fullFilePath, newMtime, newMtime)
	if err != nil {
		t.Fatalf("os.Chtimes failed on physical FUSE file: %v", err)
	}

	// 9. Read back via FUSE and verify matches exactly (with nanosecond precision)
	info, err = os.Stat(fullFilePath)
	if err != nil {
		t.Fatalf("os.Stat failed: %v", err)
	}
	if info.ModTime().Unix() != newMtime.Unix() || info.ModTime().Nanosecond() != newMtime.Nanosecond() {
		t.Errorf("Physical FUSE file mtime mismatch. Expected %v, got %v", newMtime, info.ModTime())
	}

	// 10. Check underlying SSD file directly and verify its physical mtime is synced too!
	ssdInfo, err := os.Stat(upperFilePath)
	if err != nil {
		t.Fatalf("Failed to stat underlying SSD file: %v", err)
	}
	if ssdInfo.ModTime().Unix() != newMtime.Unix() || ssdInfo.ModTime().Nanosecond() != newMtime.Nanosecond() {
		t.Errorf("Underlying SSD file mtime was NOT synced! Expected %v, got %v", newMtime, ssdInfo.ModTime())
	}
}

func TestFUSERegisterFilesExecutablePreserved(t *testing.T) {
	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()

	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)

	// 2. Initialize VirtualDir FUSE root node
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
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

	// 4. Register a virtual executable file (physically non-existent, with isExecutable = true)
	filePath := "out/siso/protoc"
	err = injectFile(t.Context(), rootNode, filePath, "deadbeef00000000000000000000000000000000", 10, tmpDir, nil, rootNode.owner, true)
	if err != nil {
		t.Fatalf("Failed to inject virtual file: %v", err)
	}

	fullFilePath := filepath.Join(mountDir, filePath)
	upperFilePath := filepath.Join(upperDir, filePath)

	// 5. Read back via FUSE and verify its mode is executable (0755)
	info, err := os.Stat(fullFilePath)
	if err != nil {
		t.Fatalf("os.Stat failed: %v", err)
	}
	if info.Mode()&0111 == 0 {
		t.Errorf("FUSE virtual file mode should be executable, but got: %v", info.Mode())
	}

	// 6. Write to FUSE file physically to trigger copy-up (simulating compilers or local writes)
	f, err := os.OpenFile(fullFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open/create file: %v", err)
	}
	if _, err := f.Write([]byte("some content")); err != nil {
		t.Fatalf("Failed to write: %v", err)
	}
	_ = f.Close()

	// 7. Verify both FUSE file and underlying physical SSD file retain executable permissions (0755)
	info, err = os.Stat(fullFilePath)
	if err != nil {
		t.Fatalf("os.Stat failed: %v", err)
	}
	if info.Mode()&0111 == 0 {
		t.Errorf("FUSE file lost executable permissions after copy-up: %v", info.Mode())
	}

	ssdInfo, err := os.Stat(upperFilePath)
	if err != nil {
		t.Fatalf("Stat on SSD file failed: %v", err)
	}
	if ssdInfo.Mode()&0111 == 0 {
		t.Errorf("Physical SSD file in upperDir lost executable permissions after copy-up: %v", ssdInfo.Mode())
	}
}

func TestFUSERegisterFilesImmediate(t *testing.T) {
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// Pre-populate fake CAS with some files
	content1 := []byte("immediate content")
	rdg1, err := fakeRE.Put(ctx, content1)
	if err != nil {
		t.Fatalf("Failed to put to fake CAS: %v", err)
	}

	content2 := []byte("on_access content")
	rdg2, err := fakeRE.Put(ctx, content2)
	if err != nil {
		t.Fatalf("Failed to put to fake CAS: %v", err)
	}

	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()
	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")
	casRoot := filepath.Join(tmpDir, "cas")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)
	_ = os.MkdirAll(casRoot, 0755)

	// 2. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:       fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:     "",
		localLower:  lowerDir,
		upperDir:    upperDir,
		casRoot:     casRoot,
		reapiClient: reapiClient,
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

	// Create cartfsServer instance
	cServer := &cartfsServer{
		rootNode:    rootNode,
		casRoot:     casRoot,
		reapiClient: reapiClient,
		owner:       rootNode.owner,
		upperDir:    upperDir,
		localLower:  lowerDir,
		mountPoint:  mountDir,
	}
	cServer.StartPrefetchWorkers(10)

	// 4. Register files
	req := &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path:    "immediate.txt",
				Hash:    rdg1.Hash,
				Size:    uint64(rdg1.SizeBytes),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_IMMEDIATE,
			},
			{
				Path:    "on_access.txt",
				Hash:    rdg2.Hash,
				Size:    uint64(rdg2.SizeBytes),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
		},
	}

	resp, err := cServer.RegisterFiles(ctx, req)
	if err != nil {
		t.Fatalf("RegisterFiles failed: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	// Wait for asynchronous prefetch to complete (since it is async)
	immediateCachePath := filepath.Join(casRoot, rdg1.Hash[:2], rdg1.Hash[2:])
	var gotStat bool
	for range 20 { // 2 seconds total timeout (20 * 100ms)
		if _, err := os.Stat(immediateCachePath); err == nil {
			gotStat = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !gotStat {
		t.Fatalf("Immediate file was not prefetched to cache (timeout)")
	}

	// Verify the content of the prefetched file in cache
	gotContent1, err := os.ReadFile(immediateCachePath)
	if err != nil {
		t.Fatalf("Failed to read prefetched file from cache: %v", err)
	}
	if !bytes.Equal(gotContent1, content1) {
		t.Errorf("Prefetched file content mismatch: got %q, want %q", gotContent1, content1)
	}

	// Verify ON_ACCESS file is NOT prefetched
	onAccessCachePath := filepath.Join(casRoot, rdg2.Hash[:2], rdg2.Hash[2:])
	if _, err := os.Stat(onAccessCachePath); err == nil {
		t.Errorf("ON_ACCESS file was pre-fetched but it shouldn't be")
	}

	// Now read ON_ACCESS file via FUSE mount to trigger fetch
	mountOnAccessPath := filepath.Join(mountDir, "on_access.txt")
	gotContent2, err := os.ReadFile(mountOnAccessPath)
	if err != nil {
		t.Fatalf("Failed to read ON_ACCESS file via FUSE: %v", err)
	}
	if !bytes.Equal(gotContent2, content2) {
		t.Errorf("ON_ACCESS file content mismatch: got %q, want %q", gotContent2, content2)
	}

	// Verify it is now in cache
	if _, err := os.Stat(onAccessCachePath); err != nil {
		t.Errorf("ON_ACCESS file was not fetched after access: %v", err)
	}
}

func TestFUSERegisterFilesLocalOutputPreserved(t *testing.T) {
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()
	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")
	casRoot := filepath.Join(tmpDir, "cas")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)
	_ = os.MkdirAll(casRoot, 0755)

	// 2. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:       fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:     "",
		localLower:  lowerDir,
		upperDir:    upperDir,
		casRoot:     casRoot,
		reapiClient: reapiClient,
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

	// Create cartfsServer instance
	cServer := &cartfsServer{
		rootNode:    rootNode,
		casRoot:     casRoot,
		reapiClient: reapiClient,
		owner:       rootNode.owner,
		upperDir:    upperDir,
		localLower:  lowerDir,
		mountPoint:  mountDir,
	}

	// Create a local output file in upperDir physically (simulating local compiler execution)
	filePath := "out_local.txt"
	upperPath := filepath.Join(upperDir, filePath)
	content := []byte("local compiler output content")
	if err := os.WriteFile(upperPath, content, 0644); err != nil {
		t.Fatalf("Failed to write local file to upper: %v", err)
	}

	// Compute digest of the local file
	h := sha256.Sum256(content)
	hashStr := hex.EncodeToString(h[:])
	size := int64(len(content))

	// 4. Register the file
	req := &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path:    filePath,
				Hash:    hashStr,
				Size:    uint64(size),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
		},
	}

	resp, err := cServer.RegisterFiles(ctx, req)
	if err != nil {
		t.Fatalf("RegisterFiles failed: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	// 5. Verify it was moved out of upperDir
	if _, err := os.Stat(upperPath); !os.IsNotExist(err) {
		t.Errorf("Local file was NOT deleted from upperDir: %v", err)
	}

	// 6. Verify it was moved into casRoot cache
	casPath := filepath.Join(casRoot, hashStr[:2], hashStr[2:])
	if _, err := os.Stat(casPath); err != nil {
		t.Errorf("Local file was NOT moved to CAS cache: %v", err)
	}

	// Verify content in CAS cache
	gotContent, err := os.ReadFile(casPath)
	if err != nil {
		t.Fatalf("Failed to read file from CAS cache: %v", err)
	}
	if !bytes.Equal(gotContent, content) {
		t.Errorf("CAS cache file content mismatch: got %q, want %q", gotContent, content)
	}

	// 7. Verify we can read it via FUSE mount (should hit CAS cache, no RBE calls)
	mountPath := filepath.Join(mountDir, filePath)
	gotMountContent, err := os.ReadFile(mountPath)
	if err != nil {
		t.Fatalf("Failed to read file via FUSE mount: %v", err)
	}
	if !bytes.Equal(gotMountContent, content) {
		t.Errorf("FUSE mount file content mismatch: got %q, want %q", gotMountContent, content)
	}
}

func TestFUSELocalFileDigestLazyCalculation(t *testing.T) {
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()
	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")
	casRoot := filepath.Join(tmpDir, "cas")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)
	_ = os.MkdirAll(casRoot, 0755)

	// 2. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:       fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:     "",
		localLower:  lowerDir,
		upperDir:    upperDir,
		casRoot:     casRoot,
		reapiClient: reapiClient,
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

	// Create a file via FUSE mount
	filePath := "local_write.txt"
	mountPath := filepath.Join(mountDir, filePath)
	content := []byte("hello local write")
	err = os.WriteFile(mountPath, content, 0644)
	if err != nil {
		t.Fatalf("Failed to write file via FUSE: %v", err)
	}

	// Query digest via xattr (google.digest.sha256)
	attrName := "google.digest.sha256"
	buf := make([]byte, 64)
	sz, err := syscall.Getxattr(mountPath, attrName, buf)
	if err != nil {
		t.Fatalf("Getxattr failed for %s: %v", attrName, err)
	}
	digest := string(buf[:sz])

	// Verify digest
	expectedHash := sha256.Sum256(content)
	expectedDigest := hex.EncodeToString(expectedHash[:])
	if digest != expectedDigest {
		t.Errorf("Digest mismatch (google.digest.sha256): got %q, want %q", digest, expectedDigest)
	}

	// Query digest via xattr (user.sha256)
	attrNameUser := "user.sha256"
	sz, err = syscall.Getxattr(mountPath, attrNameUser, buf)
	if err != nil {
		t.Fatalf("Getxattr failed for %s: %v", attrNameUser, err)
	}
	digestUser := string(buf[:sz])
	if digestUser != expectedDigest {
		t.Errorf("Digest mismatch (user.sha256): got %q, want %q", digestUser, expectedDigest)
	}

	// Append more data (should invalidate digest)
	f, err := os.OpenFile(mountPath, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatalf("Failed to open file for append: %v", err)
	}
	additionalContent := []byte(" additional data")
	_, err = f.Write(additionalContent)
	if err != nil {
		t.Fatalf("Failed to append to file: %v", err)
	}
	f.Close()

	// Query digest again (google.digest.sha256)
	sz, err = syscall.Getxattr(mountPath, attrName, buf)
	if err != nil {
		t.Fatalf("Getxattr failed after append: %v", err)
	}
	digest2 := string(buf[:sz])

	// Verify new digest
	expectedHash2 := sha256.Sum256(append(content, additionalContent...))
	expectedDigest2 := hex.EncodeToString(expectedHash2[:])
	if digest2 != expectedDigest2 {
		t.Errorf("Digest 2 mismatch: got %q, want %q", digest2, expectedDigest2)
	}
}

func TestFUSEDirectoryRenameRecursivePaths(t *testing.T) {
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

	// Create directory structure: dir_a/subdir_b/file_c.txt via FUSE mount
	dirA := filepath.Join(mountDir, "dir_a")
	subdirB := filepath.Join(dirA, "subdir_b")
	fileC := filepath.Join(subdirB, "file_c.txt")

	if err := os.MkdirAll(subdirB, 0755); err != nil {
		t.Fatalf("Failed to create subdirB: %v", err)
	}

	content := []byte("hello recursive paths")
	if err := os.WriteFile(fileC, content, 0644); err != nil {
		t.Fatalf("Failed to write fileC: %v", err)
	}

	// Read the file once to populate the FUSE nodes in memory!
	gotContent, err := os.ReadFile(fileC)
	if err != nil {
		t.Fatalf("Failed to read fileC before rename: %v", err)
	}
	if !bytes.Equal(gotContent, content) {
		t.Errorf("Content mismatch before rename: got %q, want %q", gotContent, content)
	}

	// Rename dir_a to dir_d
	dirD := filepath.Join(mountDir, "dir_d")
	if err := os.Rename(dirA, dirD); err != nil {
		t.Fatalf("Failed to rename dir_a to dir_d: %v", err)
	}

	// Verify that we can read the file via the new path: dir_d/subdir_b/file_c.txt
	newFileC := filepath.Join(dirD, "subdir_b", "file_c.txt")
	gotContentAfter, err := os.ReadFile(newFileC)
	if err != nil {
		t.Fatalf("Failed to read file via new path after rename (bug?): %v", err)
	}
	if !bytes.Equal(gotContentAfter, content) {
		t.Errorf("Content mismatch after rename: got %q, want %q", gotContentAfter, content)
	}

	// Verify that the old path is gone (returns ENOENT)
	_, err = os.ReadFile(fileC)
	if !os.IsNotExist(err) {
		t.Errorf("Expected old path to not exist, got err: %v", err)
	}
}

func TestFUSELazyDirectoryPopulation(t *testing.T) {
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// 1. Create a remote file in CAS
	fileContent := []byte("remote file content")
	fileDigest, err := fakeRE.Put(ctx, fileContent)
	if err != nil {
		t.Fatalf("Failed to put file to fake CAS: %v", err)
	}

	// 2. Create a remote Directory proto containing this file
	dirProto := &rpb.Directory{
		Files: []*rpb.FileNode{
			{
				Name: "remote_file.txt",
				Digest: &rpb.Digest{
					Hash:      fileDigest.Hash,
					SizeBytes: fileDigest.SizeBytes,
				},
			},
		},
	}
	dirBytes, err := proto.Marshal(dirProto)
	if err != nil {
		t.Fatalf("Failed to marshal directory proto: %v", err)
	}
	dirDigest, err := fakeRE.Put(ctx, dirBytes)
	if err != nil {
		t.Fatalf("Failed to put directory to fake CAS: %v", err)
	}

	// 3. Set up directories
	tmpDir := t.TempDir()
	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")
	casRoot := filepath.Join(tmpDir, "cas")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)
	_ = os.MkdirAll(casRoot, 0755)

	// 4. Initialize VirtualDir with the root directory digest
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		digest:      digest.Digest{Hash: dirDigest.Hash, SizeBytes: dirDigest.SizeBytes},
		owner:       fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:     "",
		localLower:  lowerDir,
		upperDir:    upperDir,
		casRoot:     casRoot,
		reapiClient: reapiClient,
	}

	opts := &fs.Options{
		NullPermissions: true,
		MountOptions: fuse.MountOptions{
			Debug:              false,
			DisableSplice:      true,
			DisableReadDirPlus: true,
		},
	}

	server, err := fs.Mount(mountDir, rootNode, opts)
	if err != nil {
		t.Fatalf("Failed to mount FUSE: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	time.Sleep(50 * time.Millisecond)

	// Verify that initially, Children() is empty (remote children are not instantiated)
	initialChildren := rootNode.Children()
	if len(initialChildren) > 0 {
		t.Errorf("Expected 0 instantiated children initially, got %d: %v", len(initialChildren), initialChildren)
	}

	// 5. Read directory (should trigger Readdir, but NOT instantiate inodes)
	entries, err := os.ReadDir(mountDir)
	if err != nil {
		t.Fatalf("Failed to ReadDir: %v", err)
	}

	if len(entries) != 1 || entries[0].Name() != "remote_file.txt" {
		t.Fatalf("Unexpected ReadDir entries: %v", entries)
	}

	// Verify Children() is STILL empty
	postReaddirChildren := rootNode.Children()
	if len(postReaddirChildren) > 0 {
		t.Errorf("Expected 0 instantiated children after ReadDir (lazy), got %d: %v", len(postReaddirChildren), postReaddirChildren)
	}

	// 6. Access the file (should trigger Lookup, which instantiates the inode)
	filePath := filepath.Join(mountDir, "remote_file.txt")
	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read file: %v", err)
	}
	if !bytes.Equal(gotContent, fileContent) {
		t.Errorf("File content mismatch: got %q, want %q", gotContent, fileContent)
	}

	// Verify Children() now contains the file
	finalChildren := rootNode.Children()
	if len(finalChildren) != 1 {
		t.Errorf("Expected 1 instantiated child after access, got %d: %v", len(finalChildren), finalChildren)
	}
}

func TestFUSERegisterFilesSizeMismatchDeleted(t *testing.T) {
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()
	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")
	casRoot := filepath.Join(tmpDir, "cas")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)
	_ = os.MkdirAll(casRoot, 0755)

	// 2. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:       fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:     "",
		localLower:  lowerDir,
		upperDir:    upperDir,
		casRoot:     casRoot,
		reapiClient: reapiClient,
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

	// Create cartfsServer instance
	cServer := &cartfsServer{
		rootNode:    rootNode,
		casRoot:     casRoot,
		reapiClient: reapiClient,
		owner:       rootNode.owner,
		upperDir:    upperDir,
		localLower:  lowerDir,
		mountPoint:  mountDir,
	}

	// Prepare remote content (valid)
	validContent := bytes.Repeat([]byte("a"), 100)
	validDigest, err := fakeRE.Put(ctx, validContent)
	if err != nil {
		t.Fatalf("Failed to put valid file to fake CAS: %v", err)
	}
	validHash := validDigest.Hash
	validSize := validDigest.SizeBytes

	// Create a corrupted local file in upperDir (simulating cancelled local racer)
	filePath := "corrupted_racer.txt"
	upperPath := filepath.Join(upperDir, filePath)
	corruptedContent := []byte("truncated") // size 9, mismatch with 100
	if err := os.WriteFile(upperPath, corruptedContent, 0644); err != nil {
		t.Fatalf("Failed to write local file to upper: %v", err)
	}

	// 4. Register the file with the valid remote size and hash
	req := &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path:    filePath,
				Hash:    validHash,
				Size:    uint64(validSize),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
		},
	}

	resp, err := cServer.RegisterFiles(ctx, req)
	if err != nil {
		t.Fatalf("RegisterFiles failed: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	// 5. Verify it was DELETED from upperDir due to size mismatch
	if _, err := os.Stat(upperPath); !os.IsNotExist(err) {
		t.Errorf("Corrupted file was NOT deleted from upperDir: %v", err)
	}

	// 6. Verify we can read it via FUSE mount (should fetch from fake RE)
	mountPath := filepath.Join(mountDir, filePath)
	gotContent, err := os.ReadFile(mountPath)
	if err != nil {
		t.Fatalf("Failed to read file via FUSE: %v", err)
	}
	if !bytes.Equal(gotContent, validContent) {
		t.Errorf("Content mismatch: got %q, want %q", gotContent, validContent)
	}
}

func TestFUSEMetricsVirtualFile(t *testing.T) {
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// Reset global metrics before test
	globalMetrics = VFSMetrics{}

	// 1. Re-create hermetic directories for test
	tmpDir := t.TempDir()
	upperDir := filepath.Join(tmpDir, "upper")
	lowerDir := filepath.Join(tmpDir, "lower")
	mountDir := filepath.Join(tmpDir, "mount")
	casRoot := filepath.Join(tmpDir, "cas")

	_ = os.MkdirAll(upperDir, 0755)
	_ = os.MkdirAll(lowerDir, 0755)
	_ = os.MkdirAll(mountDir, 0755)
	_ = os.MkdirAll(casRoot, 0755)

	// 2. Initialize VirtualDir FUSE root node
	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755,
			Owner: fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
			Mtime: uint64(now.Unix()),
		},
		owner:       fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:     "",
		localLower:  lowerDir,
		upperDir:    upperDir,
		casRoot:     casRoot,
		reapiClient: reapiClient,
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

	// Expose the metrics via a virtual file in the FUSE mount (simulating main.go registration)
	metricsNode := &DynamicMetricsNode{
		owner: rootNode.owner,
	}
	metricsInode := rootNode.NewPersistentInode(ctx, metricsNode, fs.StableAttr{Mode: syscall.S_IFREG})
	rootNode.AddChild(".siso_vfs_metrics.json", metricsInode, true)
	_ = rootNode.NotifyEntry(".siso_vfs_metrics.json")

	// 4. Perform FUSE operations to generate metrics
	filePath := filepath.Join(mountDir, "test_file.txt")
	writeContent := []byte("hello metrics world")

	// Write operation
	if err := os.WriteFile(filePath, writeContent, 0644); err != nil {
		t.Fatalf("Failed to write file via FUSE: %v", err)
	}

	// Read operation
	readContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read file via FUSE: %v", err)
	}
	if !bytes.Equal(readContent, writeContent) {
		t.Fatalf("Content mismatch: got %q, want %q", readContent, writeContent)
	}

	// 5. Read and parse the metrics virtual file
	metricsPath := filepath.Join(mountDir, ".siso_vfs_metrics.json")
	metricsBytes, err := os.ReadFile(metricsPath)
	if err != nil {
		t.Fatalf("Failed to read metrics virtual file: %v", err)
	}

	var metrics VFSMetrics
	if err := json.Unmarshal(metricsBytes, &metrics); err != nil {
		t.Fatalf("Failed to parse metrics JSON: %v. Content: %q", err, string(metricsBytes))
	}

	// 6. Assert metrics are captured correctly
	if metrics.Write.Count == 0 {
		t.Errorf("Expected non-zero Write count")
	}
	if metrics.Write.TotalBytes != uint64(len(writeContent)) {
		t.Errorf("Expected Write.TotalBytes to be %d, got %d", len(writeContent), metrics.Write.TotalBytes)
	}

	if metrics.Read.Count == 0 {
		t.Errorf("Expected non-zero Read count")
	}
	if metrics.Read.TotalBytes != uint64(len(writeContent)) {
		t.Errorf("Expected Read.TotalBytes to be %d, got %d", len(writeContent), metrics.Read.TotalBytes)
	}

	if metrics.Lookup.Count == 0 {
		t.Errorf("Expected non-zero Lookup count")
	}
}

func TestFUSEHardlink(t *testing.T) {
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
			Nlink: 2,
		},
		owner:      fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:    "",
		localLower: lowerDir,
		upperDir:   upperDir,
	}

	opts := &fs.Options{
		NullPermissions: true,
		MountOptions: fuse.MountOptions{
			Debug: false,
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

	// 4. Create file1
	file1Path := filepath.Join(mountDir, "file1")
	content1 := []byte("hello hardlink\n")
	if err := os.WriteFile(file1Path, content1, 0644); err != nil {
		t.Fatalf("Failed to create file1: %v", err)
	}

	// 5. Verify file1 Nlink is 1
	fi1, err := os.Stat(file1Path)
	if err != nil {
		t.Fatalf("Failed to stat file1: %v", err)
	}
	stat1, ok := fi1.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("Failed to get raw syscall.Stat_t for file1")
	}
	if stat1.Nlink != 1 {
		t.Errorf("Expected file1 Nlink to be 1, got %d", stat1.Nlink)
	}

	// 6. Try to create hardlink, verify it fails with EPERM (which is what we return to trigger fallback)
	file2Path := filepath.Join(mountDir, "file2")
	err = os.Link(file1Path, file2Path)
	if err == nil {
		t.Fatalf("Expected hardlink to fail with EPERM, but it succeeded!")
	}
	var linkErr *os.LinkError
	if !errors.As(err, &linkErr) {
		t.Fatalf("Expected *os.LinkError, got %T: %v", err, err)
	}
	if !errors.Is(linkErr.Err, syscall.EPERM) {
		t.Errorf("Expected Link error to be EPERM (to trigger fallback), got %v", linkErr.Err)
	}

	// 7. Verify file2 was NOT created
	if _, err := os.Stat(file2Path); !os.IsNotExist(err) {
		t.Errorf("Expected file2 to not exist, but stat returned: %v", err)
	}

	// 8. Verify file1 Nlink remains 1
	fi1, err = os.Stat(file1Path)
	if err != nil {
		t.Fatalf("Failed to stat file1: %v", err)
	}
	stat1 = fi1.Sys().(*syscall.Stat_t)
	if stat1.Nlink != 1 {
		t.Errorf("Expected file1 Nlink to remain 1, got %d", stat1.Nlink)
	}
}

func TestFUSESetuid(t *testing.T) {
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
			Nlink: 2,
		},
		owner:      fuse.Owner{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())},
		relPath:    "",
		localLower: lowerDir,
		upperDir:   upperDir,
	}

	opts := &fs.Options{
		NullPermissions: true,
		MountOptions: fuse.MountOptions{
			Debug: false,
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

	// 4. Create file
	filePath := filepath.Join(mountDir, "test_setuid")
	if err := os.WriteFile(filePath, []byte("test"), 0644); err != nil {
		t.Fatalf("Failed to create file: %v", err)
	}

	// 5. Chmod to 0o4755 (Setuid + rwxr-xr-x) using Go's os.ModeSetuid
	targetMode := os.FileMode(0755) | os.ModeSetuid
	if err := os.Chmod(filePath, targetMode); err != nil {
		t.Fatalf("Failed to os.Chmod to 0o4755: %v", err)
	}

	// 6. Verify via os.Stat on mount (VFS view)
	fi, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("Failed to stat file: %v", err)
	}
	if fi.Mode()&os.ModeSetuid == 0 {
		t.Errorf("Expected VFS file mode to have ModeSetuid set, got %s", fi.Mode())
	}
	if fi.Mode().Perm() != 0755 {
		t.Errorf("Expected VFS file permissions to be 0755, got %s", fi.Mode().Perm())
	}

	// 7. Verify physical file in upperDir (Host OS view)
	physicalPath := filepath.Join(upperDir, "test_setuid")
	var st syscall.Stat_t
	if err := syscall.Lstat(physicalPath, &st); err != nil {
		t.Fatalf("Failed to physical stat file in upper: %v", err)
	}
	if st.Mode&syscall.S_ISUID == 0 {
		t.Errorf("Expected physical file to have S_ISUID set, raw mode: %#o", st.Mode)
	}
	if st.Mode&0o777 != 0755 {
		t.Errorf("Expected physical file permissions to be 0755, raw mode: %#o", st.Mode)
	}
}
