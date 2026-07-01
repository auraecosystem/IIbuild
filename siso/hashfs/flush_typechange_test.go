// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// TestFlush_TypeTransitions checks that Flush replaces a stale on-disk entry
// whenever hashfs records a different type at that path (e.g. an incremental
// build where an output changed between file, symlink and directory). Without
// removing the stale entry, os.WriteFile fails EISDIR, os.Symlink/os.Remove
// fails ENOTEMPTY, and os.MkdirAll fails ENOTDIR/EEXIST.
func TestFlush_TypeTransitions(t *testing.T) {
	ctx := t.Context()
	mtime := time.Unix(1000000000, 0)
	cmdhash := []byte("cmd")
	action := digest.Digest{Hash: "actionhash", SizeBytes: 10}
	const name = "gen/out"

	// putDisk materializes the given type at root/name on local disk, with a
	// non-empty directory so RemoveAll (not Remove) is exercised.
	putDisk := func(t *testing.T, root, typ string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		switch typ {
		case "file":
			if err := os.WriteFile(p, []byte("stale-file"), 0644); err != nil {
				t.Fatal(err)
			}
		case "symlink":
			if err := os.Symlink("stale-target", p); err != nil {
				t.Fatal(err)
			}
		case "dir":
			if err := os.MkdirAll(p, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(p, "child"), []byte("stale-child"), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}

	// record registers the intended type in hashfs at root/name. A directory is
	// recorded as a not-local (build-without-the-bytes) output, which
	// materializes at flush via flushDir.
	record := func(t *testing.T, hfs *HashFS, root, typ string) {
		t.Helper()
		var err error
		switch typ {
		case "file":
			err = hfs.WriteFile(ctx, root, name, []byte("new-file"), false, mtime, cmdhash, nil)
		case "symlink":
			err = hfs.Symlink(ctx, root, "new-target", name, mtime, cmdhash, nil)
		case "dir":
			err = hfs.Update(ctx, root, []UpdateEntry{{
				Name:    name,
				Entry:   &merkletree.Entry{Name: name},
				Mode:    0o755 | fs.ModeDir,
				ModTime: mtime,
				CmdHash: cmdhash,
				Action:  action,
			}})
		}
		if err != nil {
			t.Fatalf("record %s: %v", typ, err)
		}
	}

	types := []string{"file", "symlink", "dir"}
	for _, disk := range types {
		for _, want := range types {
			if disk == want {
				continue
			}
			t.Run(disk+"_on_disk_to_"+want, func(t *testing.T) {
				root := t.TempDir()
				root, err := filepath.EvalSymlinks(root)
				if err != nil {
					t.Fatal(err)
				}
				putDisk(t, root, disk)
				hfs, err := New(ctx, Option{})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := hfs.Close(ctx); err != nil {
						t.Errorf("hfs.Close=%v", err)
					}
				})
				record(t, hfs, root, want)
				if err := hfs.Flush(ctx, root, []string{name}); err != nil {
					t.Fatalf("Flush(%s on disk -> %s)=%v; want nil (stale %s must be replaced)", disk, want, err, disk)
				}
				p := filepath.Join(root, name)
				fi, err := os.Lstat(p)
				if err != nil {
					t.Fatalf("Lstat: %v", err)
				}
				switch want {
				case "file":
					if !fi.Mode().IsRegular() {
						t.Fatalf("on-disk mode=%v; want regular file", fi.Mode())
					}
					got, err := os.ReadFile(p)
					if err != nil {
						t.Fatal(err)
					}
					if string(got) != "new-file" {
						t.Errorf("on-disk content=%q; want %q", got, "new-file")
					}
				case "symlink":
					if fi.Mode()&os.ModeSymlink == 0 {
						t.Fatalf("on-disk mode=%v; want symlink", fi.Mode())
					}
					got, err := os.Readlink(p)
					if err != nil {
						t.Fatal(err)
					}
					if got != "new-target" {
						t.Errorf("on-disk symlink -> %q; want %q", got, "new-target")
					}
				case "dir":
					if !fi.IsDir() {
						t.Fatalf("on-disk mode=%v; want directory", fi.Mode())
					}
					// The stale entry (and any children) must be gone.
					if _, err := os.Lstat(filepath.Join(p, "child")); !os.IsNotExist(err) {
						t.Errorf("stale child still present: Lstat err=%v; want not-exist", err)
					}
				}
			})
		}
	}
}
