// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestFailedTruncatingOpenDoesNotCreateUpper checks that copy-up and
// provenance changes happen only when the final physical open succeeds.
func TestFailedTruncatingOpenDoesNotCreateUpper(t *testing.T) {
	upper := t.TempDir()
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	v := New(Config{UpperDir: upper})
	node := v.newFileNode("f", v.attrNow(syscall.S_IFREG|0644, 1, 1), digest, 1, true)

	if _, _, errno := node.Open(t.Context(), syscall.O_WRONLY|syscall.O_TRUNC|syscall.O_DIRECTORY); errno == 0 {
		t.Fatalf("Open(O_WRONLY|O_TRUNC|O_DIRECTORY) succeeded, want failure")
	}
	if _, err := os.Lstat(filepath.Join(upper, "f")); !os.IsNotExist(err) {
		t.Errorf("upper exists after failed open: %v", err)
	}
	node.mu.Lock()
	gotDigest, casBacked := node.digest, node.casBacked
	node.mu.Unlock()
	if gotDigest != digest || !casBacked {
		t.Errorf("provenance after failed open = %q, %v; want %q, true", gotDigest, casBacked, digest)
	}
}
