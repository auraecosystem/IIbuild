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

func TestFUSERegisterFilesDeadlock(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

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
			_ = m.VFS.RegisterFile(ctx, filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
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

func TestFUSEDynamicFileSetattr(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	// 4. TEST ACTION: Inject a virtual file (backed by CAS) dynamically
	filePath := "out/siso/obj/base/dynamic_file.txt"
	err := m.VFS.RegisterFile(t.Context(), filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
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

func TestFUSECreateRemoveRenameCreateWithRegisterFiles(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	// 4. Call injectFile to simulate RegisterFiles for a sibling file.
	// This forces "out/siso" to become a VirtualDir node in FUSE memory!
	siblingPath := "out/siso/obj/base/foo.o"
	err := m.VFS.RegisterFile(t.Context(), siblingPath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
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

func TestFUSEOpenTruncateCASFetchFailure(t *testing.T) {
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	mountDir := m.MountDir

	// 4. Register a virtual file that has a digest but no reapiClient (so downloading will fail)
	filePath := "out/siso/obj/base/module.pcm.d"
	err := m.VFS.RegisterFile(t.Context(), filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	// 4. Register a virtual file (physically non-existent)
	filePath := "out/siso/obj/base/libtest.rlib"
	err := m.VFS.RegisterFile(t.Context(), filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, false)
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
	t.Parallel()
	m := vfstest.Mount(t, vfstest.Options{})
	upperDir := m.UpperDir
	mountDir := m.MountDir

	// 4. Register a virtual executable file (physically non-existent, with isExecutable = true)
	filePath := "out/siso/protoc"
	err := m.VFS.RegisterFile(t.Context(), filePath, "deadbeef00000000000000000000000000000000000000000000000000000000", 10, true)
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
