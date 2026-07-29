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

// TestFUSEUnionRenameEviction writes a temp file and renames it onto a name
// the kernel has already cached as non-existent. The rename must evict that
// negative dentry, so the target is visible immediately.
func TestFUSEUnionRenameEviction(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	// Write the content to a temporary file next to the target.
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

	targetPath := filepath.Join(mountDir, "build.ninja")

	// Stat the target before it exists, so the kernel caches a negative
	// dentry for it.
	if _, err := os.Stat(targetPath); err == nil || !os.IsNotExist(err) {
		t.Fatalf("Target file build.ninja should not exist before rename!")
	}
	if err := os.Rename(tempFilePath, targetPath); err != nil {
		t.Fatalf("Failed to rename file: %v", err)
	}

	// The renamed file must be visible and readable right away.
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

	// The directory listing must show it as well.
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

// TestFUSERenameOpenDescriptorSync renames a file while a descriptor on it is
// still open and keeps writing through that descriptor. The rename must not
// detach the descriptor from the file, so the target ends up with all bytes.
func TestFUSERenameOpenDescriptorSync(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	tempFilePath := filepath.Join(mountDir, "build.ninja.tmp")
	targetPath := filepath.Join(mountDir, "build.ninja")

	// Stat the target before it exists, so the kernel caches a negative
	// dentry for it.
	if _, err := os.Stat(targetPath); err == nil || !os.IsNotExist(err) {
		t.Fatalf("Target file build.ninja should not exist before rename!")
	}

	f, err := os.OpenFile(tempFilePath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open temp file: %v", err)
	}
	defer f.Close()

	chunk1 := []byte("ninja_syntax_version = 1.7.2\n")
	if _, err := f.Write(chunk1); err != nil {
		t.Fatalf("Failed to write chunk1: %v", err)
	}

	// Rename while the descriptor is still open, then keep writing to it.
	if err := os.Rename(tempFilePath, targetPath); err != nil {
		t.Fatalf("Failed to rename active temp file: %v", err)
	}

	chunk2 := []byte("build base: phony\n")
	if _, err := f.Write(chunk2); err != nil {
		t.Fatalf("Failed to write chunk2 to descriptor after rename: %v", err)
	}

	if err := f.Close(); err != nil {
		t.Fatalf("Failed to close active descriptor: %v", err)
	}

	// The renamed target must hold both chunks.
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

// TestFUSEGNGenSisoNinja is the rename-eviction case one level down, in a
// subdirectory created through the mount: how gn gen produces
// out/siso/build.ninja.
func TestFUSEGNGenSisoNinja(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	targetDir := filepath.Join(mountDir, "out", "siso")
	targetPath := filepath.Join(targetDir, "build.ninja")

	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatalf("Failed to mkdir out/siso: %v", err)
	}

	// Siso checks for build.ninja before it exists, which caches a negative
	// lookup in out/siso.
	if _, err := os.Stat(targetPath); err == nil || !os.IsNotExist(err) {
		t.Fatalf("Target file should not exist yet: %v", err)
	}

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

	if err := os.Rename(tempFilePath, targetPath); err != nil {
		t.Fatalf("Failed to rename to build.ninja: %v", err)
	}

	// Siso loads build.ninja right after the rename.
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

// TestFUSEDirectoryRenameVisibility renames a file into a directory whose
// listing the kernel already cached, the shape rustc uses for its archives.
// The new name must appear in the next listing of that directory.
func TestFUSEDirectoryRenameVisibility(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	targetDir := filepath.Join(mountDir, "out", "siso", "lib")
	tempArchiveDir := filepath.Join(targetDir, ".temp-archive")

	if err := os.MkdirAll(tempArchiveDir, 0755); err != nil {
		t.Fatalf("Failed to create tempArchiveDir: %v", err)
	}

	tempFilePath := filepath.Join(tempArchiveDir, "tmp.a")
	content := []byte("rust_crate_binary_bytes")
	if err := os.WriteFile(tempFilePath, content, 0644); err != nil {
		t.Fatalf("Failed to write tmp.a: %v", err)
	}

	// List lib before the rename, so the kernel caches a listing without
	// libproc.rlib in it.
	entriesBefore, err := os.ReadDir(targetDir)
	if err != nil {
		t.Fatalf("Failed to ReadDir targetDir: %v", err)
	}
	for _, entry := range entriesBefore {
		if entry.Name() == "libproc.rlib" {
			t.Fatalf("libproc.rlib should not be present in directory listing yet!")
		}
	}

	// Rename across directories, then drop the source directory.
	targetPath := filepath.Join(targetDir, "libproc.rlib")
	if err := os.Rename(tempFilePath, targetPath); err != nil {
		t.Fatalf("Failed to rename file across directories: %v", err)
	}
	if err := os.Remove(tempArchiveDir); err != nil {
		t.Fatalf("Failed to rmdir temp-archive: %v", err)
	}

	// The second listing must show the renamed file, not the cached one.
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

// TestFUSESymlink creates a symlink through the mount and checks that both
// the mount and the upper layer see it as a symlink to the same target.
func TestFUSESymlink(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	linkPath := filepath.Join(mountDir, "link.txt")
	target := "target_file.txt"
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("Failed to create symlink via FUSE: %v", err)
	}

	gotTarget, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("Failed to readlink via FUSE: %v", err)
	}
	if gotTarget != target {
		t.Errorf("Readlink returned %q, want %q", gotTarget, target)
	}

	fi, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("Failed to lstat symlink via FUSE: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("File mode is %v, expected symlink", fi.Mode())
	}

	// The symlink must exist physically in the upper layer as well.
	upperLinkPath := filepath.Join(upperDir, "link.txt")
	physicalTarget, err := os.Readlink(upperLinkPath)
	if err != nil {
		t.Fatalf("Failed to read physical symlink in upperDir: %v", err)
	}
	if physicalTarget != target {
		t.Errorf("Physical symlink points to %q, want %q", physicalTarget, target)
	}
}

// TestFUSEWriteAndReadDirect writes a file through the mount with splice
// enabled and reads it back both from Go and from cat, which uses a different
// read path.
func TestFUSEWriteAndReadDirect(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{EnableSplice: true})
	mountDir := m.MountDir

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

	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output via os.ReadFile: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

	// cat reads through a path the Go runtime does not take, so it catches a
	// splice setup that returns "operation not supported".
	cmd := exec.Command("cat", filePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Failed to run cat on siso_output: %v, output: %s", err, out)
	}
	if string(out) != string(content) {
		t.Errorf("cat output expected %q, got %q", content, out)
	}
}

// TestFUSERemoveAndCreate recreates a file at a name that was just removed,
// the shape of gn clean followed by a new build. The second file must be
// readable, not shadowed by the removal.
func TestFUSERemoveAndCreate(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	filePath := filepath.Join(mountDir, "siso_output")

	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output first time: %v", err)
	}
	if _, err := f.Write([]byte("first run\n")); err != nil {
		t.Fatalf("Failed to write first time: %v", err)
	}
	_ = f.Close()

	if err := os.Remove(filePath); err != nil {
		t.Fatalf("Failed to remove siso_output: %v", err)
	}

	f, err = os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output second time: %v", err)
	}
	content := []byte("second run output\n")
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write second time: %v", err)
	}
	_ = f.Close()

	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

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

	err := os.Rename(filepath.Join(mountDir, "non_existent"), filepath.Join(mountDir, "dest"))
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !os.IsNotExist(err) {
		t.Errorf("Expected IsNotExist error, got %v", err)
	}
}

// TestFUSERotateFiles runs siso's log rotation over three builds: each run
// creates siso_output and shifts the previous ones down by one suffix. Every
// generation must keep its own content.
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

	verifyContent := func(path string, expected string) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("Failed to read %s: %v", filepath.Base(path), err)
		}
		if string(got) != expected {
			t.Errorf("%s expected %q, got %q", filepath.Base(path), expected, string(got))
		}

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

// TestFUSERotateFilesFirstRun covers the first build, where rotation renames a
// log that does not exist yet. The failed rename must not leave anything behind
// that hides the file the run then creates.
func TestFUSERotateFilesFirstRun(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	filePath := filepath.Join(mountDir, "siso_output")
	filePath0 := filepath.Join(mountDir, "siso_output.0")

	// Rotation on the first run renames a file that does not exist.
	err := os.Rename(filePath, filePath0)
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !os.IsNotExist(err) {
		t.Errorf("Expected IsNotExist error, got %v", err)
	}

	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output: %v", err)
	}
	content := []byte("first run content\n")
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write: %v", err)
	}
	_ = f.Close()

	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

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

	f, err := os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output first time: %v", err)
	}
	if _, err := f.Write([]byte("first run content\n")); err != nil {
		t.Fatalf("Failed to write first time: %v", err)
	}
	_ = f.Close()

	// gn clean removes the log.
	if err := os.Remove(filePath); err != nil {
		t.Fatalf("Failed to remove siso_output: %v", err)
	}

	// The next run rotates, but the log is gone, so the rename fails.
	err = os.Rename(filePath, filePath0)
	if err == nil {
		t.Fatal("Expected error renaming non-existent file, got nil")
	}
	if !os.IsNotExist(err) {
		t.Errorf("Expected IsNotExist error, got %v", err)
	}

	f, err = os.Create(filePath)
	if err != nil {
		t.Fatalf("Failed to create siso_output second time: %v", err)
	}
	content := []byte("second run content\n")
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Failed to write second time: %v", err)
	}
	_ = f.Close()

	gotContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read siso_output: %v", err)
	}
	if string(gotContent) != string(content) {
		t.Errorf("Expected content %q, got %q", content, gotContent)
	}

	cmd := exec.Command("cat", filePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cat failed: %v, output: %s", err, out)
	}
	if string(out) != string(content) {
		t.Errorf("cat output expected %q, got %q", content, out)
	}
}

// TestFUSELocalFileDigestLazyCalculation checks the digest xattrs on a locally
// written file: they report the content hash under both names, and a later
// append invalidates the cached digest.
func TestFUSELocalFileDigestLazyCalculation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	mountDir := m.MountDir

	filePath := "local_write.txt"
	mountPath := filepath.Join(mountDir, filePath)
	content := []byte("hello local write")
	err := os.WriteFile(mountPath, content, 0644)
	if err != nil {
		t.Fatalf("Failed to write file via FUSE: %v", err)
	}

	attrName := "google.digest.sha256"
	buf := make([]byte, 64)
	sz, err := syscall.Getxattr(mountPath, attrName, buf)
	if err != nil {
		t.Fatalf("Getxattr failed for %s: %v", attrName, err)
	}
	digest := string(buf[:sz])

	expectedHash := sha256.Sum256(content)
	expectedDigest := hex.EncodeToString(expectedHash[:])
	if digest != expectedDigest {
		t.Errorf("Digest mismatch (google.digest.sha256): got %q, want %q", digest, expectedDigest)
	}

	attrNameUser := "user.sha256"
	sz, err = syscall.Getxattr(mountPath, attrNameUser, buf)
	if err != nil {
		t.Fatalf("Getxattr failed for %s: %v", attrNameUser, err)
	}
	digestUser := string(buf[:sz])
	if digestUser != expectedDigest {
		t.Errorf("Digest mismatch (user.sha256): got %q, want %q", digestUser, expectedDigest)
	}

	// Appending must invalidate the cached digest.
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

	sz, err = syscall.Getxattr(mountPath, attrName, buf)
	if err != nil {
		t.Fatalf("Getxattr failed after append: %v", err)
	}
	digest2 := string(buf[:sz])

	expectedHash2 := sha256.Sum256(append(content, additionalContent...))
	expectedDigest2 := hex.EncodeToString(expectedHash2[:])
	if digest2 != expectedDigest2 {
		t.Errorf("Digest 2 mismatch: got %q, want %q", digest2, expectedDigest2)
	}
}

// TestFUSEDirectoryRenameRecursivePaths renames a directory that already has
// instantiated child nodes. Every descendant must be reachable under the new
// path and gone from the old one.
func TestFUSEDirectoryRenameRecursivePaths(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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

	// Read the file once, so its FUSE nodes exist before the rename.
	gotContent, err := os.ReadFile(fileC)
	if err != nil {
		t.Fatalf("Failed to read fileC before rename: %v", err)
	}
	if !bytes.Equal(gotContent, content) {
		t.Errorf("Content mismatch before rename: got %q, want %q", gotContent, content)
	}

	dirD := filepath.Join(mountDir, "dir_d")
	if err := os.Rename(dirA, dirD); err != nil {
		t.Fatalf("Failed to rename dir_a to dir_d: %v", err)
	}

	newFileC := filepath.Join(dirD, "subdir_b", "file_c.txt")
	gotContentAfter, err := os.ReadFile(newFileC)
	if err != nil {
		t.Fatalf("Failed to read file via new path after rename (bug?): %v", err)
	}
	if !bytes.Equal(gotContentAfter, content) {
		t.Errorf("Content mismatch after rename: got %q, want %q", gotContentAfter, content)
	}

	// The old path must be gone.
	_, err = os.ReadFile(fileC)
	if !os.IsNotExist(err) {
		t.Errorf("Expected old path to not exist, got err: %v", err)
	}
}

// TestFUSEMetricsVirtualFile checks that the virtual metrics file reports the
// FUSE operations the mount just served.
func TestFUSEMetricsVirtualFile(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	mountDir := m.MountDir

	// main.go registers the metrics file the same way.
	m.VFS.AddMetricsFile(ctx, ".sitc_metrics.json")

	// Generate metrics with a write and a read.
	filePath := filepath.Join(mountDir, "test_file.txt")
	writeContent := []byte("hello metrics world")

	if err := os.WriteFile(filePath, writeContent, 0644); err != nil {
		t.Fatalf("Failed to write file via FUSE: %v", err)
	}

	readContent, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read file via FUSE: %v", err)
	}
	if !bytes.Equal(readContent, writeContent) {
		t.Fatalf("Content mismatch: got %q, want %q", readContent, writeContent)
	}

	metricsPath := filepath.Join(mountDir, ".sitc_metrics.json")
	metricsBytes, err := os.ReadFile(metricsPath)
	if err != nil {
		t.Fatalf("Failed to read metrics virtual file: %v", err)
	}

	var got metrics.Metrics
	if err := json.Unmarshal(metricsBytes, &got); err != nil {
		t.Fatalf("Failed to parse metrics JSON: %v. Content: %q", err, string(metricsBytes))
	}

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

// TestFUSEHardlink checks that link() fails with EPERM, which is what makes
// callers fall back to copying, and that the failed link leaves no trace.
func TestFUSEHardlink(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{EnableSplice: true})
	mountDir := m.MountDir

	file1Path := filepath.Join(mountDir, "file1")
	content1 := []byte("hello hardlink\n")
	if err := os.WriteFile(file1Path, content1, 0644); err != nil {
		t.Fatalf("Failed to create file1: %v", err)
	}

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

	if _, err := os.Stat(file2Path); !os.IsNotExist(err) {
		t.Errorf("Expected file2 to not exist, but stat returned: %v", err)
	}

	fi1, err = os.Stat(file1Path)
	if err != nil {
		t.Fatalf("Failed to stat file1: %v", err)
	}
	stat1 = fi1.Sys().(*syscall.Stat_t)
	if stat1.Nlink != 1 {
		t.Errorf("Expected file1 Nlink to remain 1, got %d", stat1.Nlink)
	}
}

// TestFUSESetuid checks that a setuid bit set through the mount survives in
// both the VFS view and the physical upper file.
func TestFUSESetuid(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{EnableSplice: true})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	filePath := filepath.Join(mountDir, "test_setuid")
	if err := os.WriteFile(filePath, []byte("test"), 0644); err != nil {
		t.Fatalf("Failed to create file: %v", err)
	}

	targetMode := os.FileMode(0755) | os.ModeSetuid
	if err := os.Chmod(filePath, targetMode); err != nil {
		t.Fatalf("Failed to os.Chmod to 0o4755: %v", err)
	}

	// The mount's own view.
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

	// The host's view of the upper file.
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
