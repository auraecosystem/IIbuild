// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"os"
	"path/filepath"
	"testing"
)

// expandFlushDirs must de-duplicate its input even when no directory entry is
// present. A duplicate path makes the Flush loop block on an already-drained
// e.lready channel (a stall) and can trigger a redundant second flush, so
// duplicates must be removed regardless of whether a directory was expanded. A
// duplicate path is realistically reachable via cmd.AllOutputs() when the
// depfile is also a declared file output and there are no directory outputs.
//
// Case A checks the no-directory input: every path routes through the dedup
// machinery, so the duplicate collapses to one. Case B checks that dedup still
// holds when a directory IS present and is expanded to its members.
func TestExpandFlushDirs_DedupsWithoutDirectory(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	hfs, err := New(ctx, Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hfs.Close(ctx)
	if err := hfs.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	countOf := func(got []string, want string) int {
		n := 0
		for _, p := range got {
			if p == want {
				n++
			}
		}
		return n
	}

	// Case A: a duplicate path with NO directory entry in the tree. foo.o and
	// foo.o.d are plain files; foo.o.d appears twice (e.g. the depfile is also
	// a declared file output). expandFlushDirs must still return it once.
	t.Run("DuplicateNoDirectory", func(t *testing.T) {
		for _, name := range []string{"foo.o", "foo.o.d"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte("X"), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := hfs.Stat(ctx, root, name); err != nil {
				t.Fatal(err)
			}
		}

		got := hfs.expandFlushDirs(ctx, root, []string{"foo.o", "foo.o.d", "foo.o.d"})
		if n := countOf(got, "foo.o.d"); n != 1 {
			t.Errorf("expandFlushDirs emitted %q %d times; want 1 (result=%v); a no-directory input must still be deduped", "foo.o.d", n, got)
		}
	})

	// Case B (sanity): the same duplicate WITH a directory entry present is
	// also deduped while the directory is expanded to its members.
	t.Run("DuplicateWithDirectory", func(t *testing.T) {
		if err := os.MkdirAll(filepath.Join(root, "d"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "d", "x"), []byte("D"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := hfs.ReadDir(ctx, root, "d"); err != nil {
			t.Fatal(err)
		}

		got := hfs.expandFlushDirs(ctx, root, []string{"d", "foo.o.d", "foo.o.d"})
		if n := countOf(got, "foo.o.d"); n != 1 {
			t.Errorf("expandFlushDirs (directory present) emitted %q %d times; want 1 (result=%v)", "foo.o.d", n, got)
		}
	})
}
