// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// End-to-end tests that mutate the mount: create, write, rename, remove and
// the interactions between them.

package vfs_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"go.chromium.org/build/siso/reapi/reapitest"

	"go.chromium.org/build/sitc/metrics"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

func TestFUSEUnionRenameEviction(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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

func TestFUSESymlink(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	upperDir := m.UpperDir
	mountDir := m.MountDir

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

func TestFUSEWriteAndReadDirect(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{EnableSplice: true})
	mountDir := m.MountDir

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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	// Rename non-existent file
	err := os.Rename(filepath.Join(mountDir, "non_existent"), filepath.Join(mountDir, "dest"))
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	// check error is ENOENT
	if !os.IsNotExist(err) {
		t.Errorf("Expected IsNotExist error, got %v", err)
	}
}

func TestFUSERotateFiles(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	filePath := filepath.Join(mountDir, "siso_output")
	filePath0 := filepath.Join(mountDir, "siso_output.0")

	// 1. Try to rename when it doesn't exist (should fail with ENOENT)
	err := os.Rename(filePath, filePath0)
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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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

func TestFUSELocalFileDigestLazyCalculation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	mountDir := m.MountDir

	// Create a file via FUSE mount
	filePath := "local_write.txt"
	mountPath := filepath.Join(mountDir, filePath)
	content := []byte("hello local write")
	err := os.WriteFile(mountPath, content, 0644)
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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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

func TestFUSEMetricsVirtualFile(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	mountDir := m.MountDir

	// Expose the metrics via a virtual file in the FUSE mount (simulating main.go registration)
	m.VFS.AddMetricsFile(ctx, ".sitc_metrics.json")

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
	metricsPath := filepath.Join(mountDir, ".sitc_metrics.json")
	metricsBytes, err := os.ReadFile(metricsPath)
	if err != nil {
		t.Fatalf("Failed to read metrics virtual file: %v", err)
	}

	var got metrics.Metrics
	if err := json.Unmarshal(metricsBytes, &got); err != nil {
		t.Fatalf("Failed to parse metrics JSON: %v. Content: %q", err, string(metricsBytes))
	}

	// 6. Assert metrics are captured correctly
	if got.Write.Count == 0 {
		t.Errorf("Expected non-zero Write count")
	}
	if got.Write.TotalBytes != uint64(len(writeContent)) {
		t.Errorf("Expected Write.TotalBytes to be %d, got %d", len(writeContent), got.Write.TotalBytes)
	}

	if got.Read.Count == 0 {
		t.Errorf("Expected non-zero Read count")
	}
	if got.Read.TotalBytes != uint64(len(writeContent)) {
		t.Errorf("Expected Read.TotalBytes to be %d, got %d", len(writeContent), got.Read.TotalBytes)
	}

	if got.Lookup.Count == 0 {
		t.Errorf("Expected non-zero Lookup count")
	}
}

func TestFUSEHardlink(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{EnableSplice: true})
	mountDir := m.MountDir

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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{EnableSplice: true})
	upperDir := m.UpperDir
	mountDir := m.MountDir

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
