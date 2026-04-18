// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package osfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestFileDigestFromXattr_AutoDisable verifies that consecutive probe
// failures disable the xattr digest feature for the rest of the OSFS
// lifetime, so that filesystems without the configured digest xattr
// (e.g. a plain ext4 dev workstation) stop paying per-call lgetxattr.
func TestFileDigestFromXattr_AutoDisable(t *testing.T) {
	ctx := context.Background()
	// Use a name unlikely to ever be set on a temp file; the point
	// is to exercise the failure path regardless of whether the
	// underlying filesystem supports xattrs (we treat ENODATA and
	// ENOTSUP identically).
	ofs := New(ctx, "test", Option{DigestXattrName: "user.siso.test.absent"})

	dir := t.TempDir()
	fname := filepath.Join(dir, "f")
	if err := os.WriteFile(fname, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Up to (threshold - 1) consecutive failures must not disable.
	for i := 0; i < xattrDisableThreshold-1; i++ {
		_, err := ofs.FileDigestFromXattr(ctx, fname, 5)
		if err == nil {
			t.Fatalf("probe %d: unexpectedly succeeded; test assumes xattr is absent", i)
		}
		if errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("probe %d: prematurely disabled (returned ErrUnsupported)", i)
		}
	}
	if ofs.xattrDisabled.Load() {
		t.Fatalf("disabled after only %d failures; want >= %d", xattrDisableThreshold-1, xattrDisableThreshold)
	}

	// The threshold-th failure should flip the disabled flag; still a
	// real syscall error returned for this call.
	_, err := ofs.FileDigestFromXattr(ctx, fname, 5)
	if err == nil {
		t.Fatal("threshold probe unexpectedly succeeded")
	}
	if !ofs.xattrDisabled.Load() {
		t.Fatalf("should be disabled after %d failures", xattrDisableThreshold)
	}

	// Subsequent probes must short-circuit to ErrUnsupported without
	// issuing a syscall. We can't observe "no syscall" directly here,
	// but we can observe the sentinel return value.
	_, err = ofs.FileDigestFromXattr(ctx, fname, 5)
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("after disable: got err=%v; want ErrUnsupported", err)
	}
}
