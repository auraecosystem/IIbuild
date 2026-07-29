// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// TestCopyUpPreservesZeroMode verifies that mode 000 is treated as a real
// permission mode, rather than as a missing mode that should default to 0644.
// Checking the materialized inode directly keeps this test valid when run as
// root, where a subsequent truncate or open would not reliably return EACCES.
func TestCopyUpPreservesZeroMode(t *testing.T) {
	for _, tc := range []struct {
		name    string
		empty   bool
		content []byte
	}{
		{
			name:    "content",
			content: []byte("lower content"),
		},
		{
			name:  "empty",
			empty: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lower := t.TempDir()
			upper := t.TempDir()
			const relPath = "sub/file"
			if !tc.empty {
				lowerPath := filepath.Join(lower, relPath)
				if err := os.MkdirAll(filepath.Dir(lowerPath), 0755); err != nil {
					t.Fatalf("MkdirAll: %v", err)
				}
				// The source is readable because this test is about preserving
				// the node's virtual mode on the new upper inode.
				if err := os.WriteFile(lowerPath, tc.content, 0644); err != nil {
					t.Fatalf("WriteFile(lower): %v", err)
				}
			}

			v := New(Config{UpperDir: upper, LocalLower: lower})
			node := v.newFileNode(relPath, v.attrNow(syscall.S_IFREG, uint64(len(tc.content)), 1), "", int64(len(tc.content)), false)
			upperPath := filepath.Join(upper, relPath)
			if err := os.MkdirAll(filepath.Dir(upperPath), 0755); err != nil {
				t.Fatalf("MkdirAll(upper): %v", err)
			}
			node.mu.Lock()
			errno := node.copyUpLocked(t.Context(), upperPath, tc.empty)
			node.mu.Unlock()
			if errno != 0 {
				t.Fatalf("copyUpLocked(empty=%v): %v", tc.empty, errno)
			}

			info, err := os.Lstat(upperPath)
			if err != nil {
				t.Fatalf("Lstat(upper): %v", err)
			}
			if got := info.Mode().Perm(); got != 0 {
				t.Errorf("upper mode = %#o, want 0000", got)
			}
			if got := info.Size(); got != int64(len(tc.content)) {
				t.Errorf("upper size = %d, want %d", got, len(tc.content))
			}
		})
	}
}

// TestCopyUpPreservesModeUnderRestrictiveUmask runs its assertions in a
// subprocess because umask is process-global and changing it in the main test
// process would race unrelated tests. Mode 0666 is deliberately broader than
// umask 0077 permits, so every physical creation path must restore it via the
// newly opened descriptor.
func TestCopyUpPreservesModeUnderRestrictiveUmask(t *testing.T) {
	const helperEnv = "SITC_VFS_RESTRICTIVE_UMASK_HELPER"
	if os.Getenv(helperEnv) != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCopyUpPreservesModeUnderRestrictiveUmask$")
		cmd.Env = append(os.Environ(), helperEnv+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restrictive-umask helper: %v\n%s", err, output)
		}
		return
	}

	oldUmask := syscall.Umask(0077)
	defer syscall.Umask(oldUmask)

	const (
		relPath  = "sub/file"
		wantMode = os.FileMode(0666)
	)
	newNode := func(t *testing.T, content []byte) (*VirtualFileNode, string) {
		t.Helper()
		lower := t.TempDir()
		upper := t.TempDir()
		lowerPath := filepath.Join(lower, relPath)
		if err := os.MkdirAll(filepath.Dir(lowerPath), 0755); err != nil {
			t.Fatalf("MkdirAll(lower): %v", err)
		}
		if err := os.WriteFile(lowerPath, content, 0600); err != nil {
			t.Fatalf("WriteFile(lower): %v", err)
		}
		if err := os.Chmod(lowerPath, wantMode); err != nil {
			t.Fatalf("Chmod(lower): %v", err)
		}
		v := New(Config{UpperDir: upper, LocalLower: lower})
		node := v.newFileNode(relPath, v.attrNow(syscall.S_IFREG|uint32(wantMode), uint64(len(content)), 1), "", int64(len(content)), false)
		upperPath := filepath.Join(upper, relPath)
		if err := os.MkdirAll(filepath.Dir(upperPath), 0755); err != nil {
			t.Fatalf("MkdirAll(upper): %v", err)
		}
		return node, upperPath
	}
	checkUpper := func(t *testing.T, upperPath string, wantSize int64) {
		t.Helper()
		info, err := os.Lstat(upperPath)
		if err != nil {
			t.Fatalf("Lstat(upper): %v", err)
		}
		if got := info.Mode().Perm(); got != wantMode {
			t.Errorf("upper mode = %#o, want %#o", got, wantMode)
		}
		if got := info.Size(); got != wantSize {
			t.Errorf("upper size = %d, want %d", got, wantSize)
		}
	}

	t.Run("content", func(t *testing.T) {
		content := []byte("lower content")
		node, upperPath := newNode(t, content)
		node.mu.Lock()
		errno := node.copyUpLocked(t.Context(), upperPath, false)
		node.mu.Unlock()
		if errno != 0 {
			t.Fatalf("copyUpLocked(content): %v", errno)
		}
		checkUpper(t, upperPath, int64(len(content)))
		if got, err := os.ReadFile(upperPath); err != nil || string(got) != string(content) {
			t.Errorf("ReadFile(upper) = %q, %v; want %q", got, err, content)
		}
	})

	t.Run("empty", func(t *testing.T) {
		node, upperPath := newNode(t, nil)
		node.mu.Lock()
		errno := node.copyUpLocked(t.Context(), upperPath, true)
		node.mu.Unlock()
		if errno != 0 {
			t.Fatalf("copyUpLocked(empty): %v", errno)
		}
		checkUpper(t, upperPath, 0)
	})

	t.Run("truncating_open", func(t *testing.T) {
		node, upperPath := newNode(t, []byte("discarded"))
		fh, _, errno := node.Open(t.Context(), syscall.O_WRONLY|syscall.O_TRUNC)
		if errno != 0 {
			t.Fatalf("Open(O_WRONLY|O_TRUNC): %v", errno)
		}
		handle, ok := fh.(*VirtualFileHandle)
		if !ok {
			t.Fatalf("Open handle = %T, want *VirtualFileHandle", fh)
		}
		if errno := handle.Release(t.Context()); errno != 0 {
			t.Fatalf("Release: %v", errno)
		}
		checkUpper(t, upperPath, 0)
	})
}
