// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// TestFlush_PopulatedDirReplacesStaleNonDir covers a trailing-slash directory
// output whose path is still a stale file or symlink on disk from a previous
// build. Flush expands the directory into its members and flushes them
// concurrently; each member's flush MkdirAll's its parent. The parent directory
// must be materialized (stale entry removed, directory created) before any
// member flush runs, or a member races ahead and MkdirAll fails ENOTDIR (or
// follows the stale symlink). Many members make the race reliable.
func TestFlush_PopulatedDirReplacesStaleNonDir(t *testing.T) {
	ctx := t.Context()
	mtime := time.Unix(1000000000, 0)
	cmdhash := []byte("cmd")
	action := digest.Digest{Hash: "actionhash", SizeBytes: 10}
	const dir = "gen/out"
	const nchild = 24

	for _, disk := range []string{"file", "symlink"} {
		t.Run(disk, func(t *testing.T) {
			root := t.TempDir()
			root, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(root, dir)
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatal(err)
			}
			switch disk {
			case "file":
				if err := os.WriteFile(p, []byte("stale-file"), 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("stale-target", p); err != nil {
					t.Fatal(err)
				}
			}

			hfs, err := New(ctx, Option{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := hfs.Close(ctx); err != nil {
					t.Errorf("hfs.Close=%v", err)
				}
			})

			// Record the directory as a not-local (build-without-the-bytes)
			// output, plus many member files under it.
			if err := hfs.Update(ctx, root, []UpdateEntry{{
				Name:    dir,
				Entry:   &merkletree.Entry{Name: dir},
				Mode:    0o755 | fs.ModeDir,
				ModTime: mtime,
				CmdHash: cmdhash,
				Action:  action,
			}}); err != nil {
				t.Fatalf("update dir: %v", err)
			}
			for i := range nchild {
				child := fmt.Sprintf("%s/child%02d", dir, i)
				if err := hfs.WriteFile(ctx, root, child, []byte("c"), false, mtime, cmdhash, nil); err != nil {
					t.Fatalf("writefile %s: %v", child, err)
				}
			}

			if err := hfs.Flush(ctx, root, []string{dir + "/"}); err != nil {
				t.Fatalf("Flush(populated dir over stale %s)=%v; want nil", disk, err)
			}

			fi, err := os.Lstat(p)
			if err != nil {
				t.Fatalf("Lstat(dir): %v", err)
			}
			if !fi.IsDir() {
				t.Fatalf("on-disk mode=%v; want directory", fi.Mode())
			}
			for i := range nchild {
				cp := filepath.Join(p, fmt.Sprintf("child%02d", i))
				b, err := os.ReadFile(cp)
				if err != nil || string(b) != "c" {
					t.Errorf("child%02d = %q, err=%v; want %q", i, b, err, "c")
				}
			}
		})
	}
}
