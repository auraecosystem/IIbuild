// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/path"
)

// TestFlush_CreatesMissingParents: flush creates missing parent
// directories on demand; a file recorded under a directory chain that
// exists nowhere on disk must still materialize.
func TestFlush_CreatesMissingParents(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	hfs, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hfs.Close(ctx)
	if err := hfs.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	const name = "out/deep/nested/gen/file.txt"
	body := []byte("content")
	// Nothing exists on disk yet, including every parent directory.
	if err := hfs.WriteFile(ctx, dir, path.Path(name), body, false, time.Now(), []byte("cmdhash"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "out")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("precondition: out/ exists on disk already: %v", err)
	}

	if err := hfs.Flush(ctx, dir, []path.Path{path.Path(name)}); err != nil {
		t.Fatalf("Flush(%q) = %v; want nil (parents created on demand)", name, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("ReadFile after flush: %v", err)
	}
	if string(got) != string(body) {
		t.Errorf("flushed content = %q; want %q", got, body)
	}
}
