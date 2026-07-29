// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// End-to-end tests for files registered by digest. They exercise the
// interaction between RegisterFiles and ordinary filesystem operations.

package vfs_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestFUSERegisterFilesDeadlock registers files while FUSE operations run on
// the same directory. RegisterFiles and the FUSE handlers take the tree lock
// and the kernel's inode locks in opposite orders, so a wrong order deadlocks
// the daemon.
func TestFUSERegisterFilesDeadlock(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	targetDir := filepath.Join(mountDir, "out", "siso", "lib")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatalf("Failed to create targetDir: %v", err)
	}

	// Mutate the directory in the background: create, unlink and lookup.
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
				// Each round takes exclusive kernel locks and sends FUSE requests.
				if f, err := os.Create(dummyFile); err == nil {
					_ = f.Close()
					_ = os.Remove(dummyFile)
				}
				time.Sleep(100 * time.Microsecond)
			}
		}
	}()

	// Register files concurrently, the way the gRPC server does.
	doneChan := make(chan struct{})
	go func() {
		defer close(doneChan)
		ctx := t.Context()
		for i := range 50 {
			fileName := fmt.Sprintf("dynamic_file_%d.txt", i)
			filePath := fmt.Sprintf("out/siso/lib/%s", fileName)

			// Stat the name before it exists, so the kernel caches a
			// negative dentry the registration has to evict.
			physicalPath := filepath.Join(targetDir, fileName)
			_, _ = os.Stat(physicalPath)

			_ = m.VFS.RegisterFile(ctx, filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
		}
	}()

	// A timeout here means the lock orders collided.
	select {
	case <-doneChan:
		close(stopReader)
		<-readerDone
		t.Log("PASS: Dynamic file registration completed successfully without deadlocks!")
	case <-time.After(2 * time.Second):
		t.Fatal("DEADLOCK DETECTED: injectFile / RegisterFiles gRPC call hung for more than 2 seconds due to kernel VFS lock cycles!")
	}
}

// TestFUSEDynamicFileSetattr checks that Chtimes works on a registered file
// that has no physical copy yet, and that a later stat reports the new mtime.
func TestFUSEDynamicFileSetattr(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	filePath := "out/siso/obj/base/dynamic_file.txt"
	err := m.VFS.RegisterFile(t.Context(), filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
	if err != nil {
		t.Fatalf("Failed to inject file: %v", err)
	}

	injectedMountPath := filepath.Join(mountDir, filePath)
	newMtime := time.Now().Add(-5 * time.Hour)
	if err := os.Chtimes(injectedMountPath, newMtime, newMtime); err != nil {
		t.Fatalf("Chtimes failed on dynamically injected file: %v (Expected success, but got error)", err)
	}

	fi, err := os.Stat(injectedMountPath)
	if err != nil {
		t.Fatalf("Failed to stat injected file: %v", err)
	}

	// FUSE rounds timestamps, so compare at second granularity.
	if fi.ModTime().Unix() != newMtime.Unix() {
		t.Errorf("ModTime is %v, want %v", fi.ModTime(), newMtime)
	}
}

// TestFUSECreateRemoveRenameCreateWithRegisterFiles runs the log rotation
// sequence in a directory that a registration turned into a virtual directory.
func TestFUSECreateRemoveRenameCreateWithRegisterFiles(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	// Registering a sibling turns out/siso into a virtual directory.
	siblingPath := "out/siso/obj/base/foo.o"
	err := m.VFS.RegisterFile(t.Context(), siblingPath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
	if err != nil {
		t.Fatalf("Failed to inject sibling file: %v", err)
	}

	filePath := filepath.Join(mountDir, "out", "siso", "siso_output")
	filePath0 := filepath.Join(mountDir, "out", "siso", "siso_output.0")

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

// TestFUSEOpenTruncateCASFetchFailure opens a registered file with O_TRUNC
// while its blob cannot be fetched. Truncation discards the content anyway, so
// the open must succeed instead of failing on the unreachable CAS.
func TestFUSEOpenTruncateCASFetchFailure(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	// The mount has no reapi client, so fetching this digest fails.
	filePath := "out/siso/obj/base/module.pcm.d"
	err := m.VFS.RegisterFile(t.Context(), filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
	if err != nil {
		t.Fatalf("Failed to inject virtual file: %v", err)
	}

	fullFilePath := filepath.Join(mountDir, filePath)

	f, err := os.OpenFile(fullFilePath, os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open file for writing with O_TRUNC: %v", err)
	}
	_ = f.Close()
}

// TestFUSESetattrVirtualAndPhysicalSync sets mtimes on a registered file with
// no physical copy and then on the same file after a write created one. Both
// must keep nanosecond precision, and the second must reach the upper file.
func TestFUSESetattrVirtualAndPhysicalSync(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	filePath := "out/siso/obj/base/libtest.rlib"
	err := m.VFS.RegisterFile(t.Context(), filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
	if err != nil {
		t.Fatalf("Failed to inject virtual file: %v", err)
	}

	fullFilePath := filepath.Join(mountDir, filePath)
	upperFilePath := filepath.Join(upperDir, filePath)

	// The file only exists in memory at this point.
	targetMtime := time.Unix(1700000000, 544045400)
	err = os.Chtimes(fullFilePath, targetMtime, targetMtime)
	if err != nil {
		t.Fatalf("os.Chtimes failed on virtual file: %v", err)
	}

	info, err := os.Stat(fullFilePath)
	if err != nil {
		t.Fatalf("os.Stat failed on virtual FUSE file: %v", err)
	}
	if info.ModTime().Unix() != targetMtime.Unix() || info.ModTime().Nanosecond() != targetMtime.Nanosecond() {
		t.Errorf("Virtual FUSE file mtime mismatch. Expected %v, got %v", targetMtime, info.ModTime())
	}

	// Writing creates the physical file in the upper layer.
	f, err := os.OpenFile(fullFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open/create file: %v", err)
	}
	if _, err := f.Write([]byte("some compilation outputs")); err != nil {
		t.Fatalf("Failed to write: %v", err)
	}
	_ = f.Close()

	newMtime := time.Unix(1800000000, 999000000)
	err = os.Chtimes(fullFilePath, newMtime, newMtime)
	if err != nil {
		t.Fatalf("os.Chtimes failed on physical FUSE file: %v", err)
	}

	info, err = os.Stat(fullFilePath)
	if err != nil {
		t.Fatalf("os.Stat failed: %v", err)
	}
	if info.ModTime().Unix() != newMtime.Unix() || info.ModTime().Nanosecond() != newMtime.Nanosecond() {
		t.Errorf("Physical FUSE file mtime mismatch. Expected %v, got %v", newMtime, info.ModTime())
	}

	// The upper file must carry the same mtime.
	ssdInfo, err := os.Stat(upperFilePath)
	if err != nil {
		t.Fatalf("Failed to stat underlying SSD file: %v", err)
	}
	if ssdInfo.ModTime().Unix() != newMtime.Unix() || ssdInfo.ModTime().Nanosecond() != newMtime.Nanosecond() {
		t.Errorf("Underlying SSD file mtime was NOT synced! Expected %v, got %v", newMtime, ssdInfo.ModTime())
	}
}

// TestFUSERegisterFilesExecutablePreserved checks that a registration marked
// executable stays executable, both before and after a write copies it up.
func TestFUSERegisterFilesExecutablePreserved(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	filePath := "out/siso/protoc"
	err := m.VFS.RegisterFile(t.Context(), filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, true)
	if err != nil {
		t.Fatalf("Failed to inject virtual file: %v", err)
	}

	fullFilePath := filepath.Join(mountDir, filePath)
	upperFilePath := filepath.Join(upperDir, filePath)

	info, err := os.Stat(fullFilePath)
	if err != nil {
		t.Fatalf("os.Stat failed: %v", err)
	}
	if info.Mode()&0111 == 0 {
		t.Errorf("FUSE virtual file mode should be executable, but got: %v", info.Mode())
	}

	// A local write copies the file up.
	f, err := os.OpenFile(fullFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		t.Fatalf("Failed to open/create file: %v", err)
	}
	if _, err := f.Write([]byte("some content")); err != nil {
		t.Fatalf("Failed to write: %v", err)
	}
	_ = f.Close()

	// Both the mount and the upper file must stay executable.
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
