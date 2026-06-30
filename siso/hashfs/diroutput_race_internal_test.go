// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"io/fs"
	"testing"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// TestShouldKeep_DiskMissDoesNotEvictBuildWithoutBytesDir checks that a
// local-disk miss does not evict a recorded not-local directory output or its
// members, while an explicit removal still does.
func TestShouldKeep_DiskMissDoesNotEvictBuildWithoutBytesDir(t *testing.T) {
	ctx := t.Context()
	const dir = "out/siso/gen"
	const member = "out/siso/gen/inner.txt"
	cmdhash := []byte("dircmdhash")
	action := digest.Digest{Hash: "actionhash", SizeBytes: 10}

	// record stores a not-local dir output plus one member, like RecordOutputs
	// of a remote directory output.
	record := func(t *testing.T) (*HashFS, string) {
		t.Helper()
		root := t.TempDir()
		hfs, err := New(ctx, Option{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() {
			if err := hfs.Close(ctx); err != nil {
				t.Errorf("hfs.Close=%v", err)
			}
		})
		if err := hfs.Update(ctx, root, []UpdateEntry{
			{Name: dir, Entry: &merkletree.Entry{Name: dir}, Mode: 0o755 | fs.ModeDir, CmdHash: cmdhash, Action: action},
			{Name: member, Entry: &merkletree.Entry{Name: member, Data: digest.NewData(nil, digest.Digest{Hash: "innerhash", SizeBytes: 3})}, Mode: 0o644, CmdHash: cmdhash, Action: action},
		}); err != nil {
			t.Fatalf("Update: %v", err)
		}
		return hfs, root
	}

	// negEntry builds a negative (ErrNotExist) entry. diskMiss marks a
	// local-disk probe; an explicit Remove/RemoveAll leaves it false.
	negEntry := func(diskMiss bool) *entry {
		e := newLocalEntry()
		e.err = fs.ErrNotExist
		e.diskMiss = diskMiss
		return e
	}

	memberPresent := func(t *testing.T, hfs *HashFS, root string) bool {
		t.Helper()
		_, err := hfs.Stat(ctx, root, member)
		return err == nil
	}

	t.Run("disk miss keeps the dir and its member", func(t *testing.T) {
		hfs, root := record(t)
		if _, err := hfs.directory.store(ctx, makeFullpath(root, dir), negEntry(true)); err != nil {
			t.Fatalf("store negative: %v", err)
		}
		fi, err := hfs.Stat(ctx, root, dir)
		if err != nil {
			t.Fatalf("Stat(%q)=_, %v; want present (disk miss must not evict a build-without-bytes dir)", dir, err)
		}
		if !fi.IsDir() {
			t.Errorf("Stat(%q).IsDir()=false; want true", dir)
		}
		if !memberPresent(t, hfs, root) {
			t.Errorf("member %q evicted with the dir; want preserved", member)
		}
	})

	t.Run("explicit removal still evicts", func(t *testing.T) {
		hfs, root := record(t)
		if _, err := hfs.directory.store(ctx, makeFullpath(root, dir), negEntry(false)); err != nil {
			t.Fatalf("store negative: %v", err)
		}
		if _, err := hfs.Stat(ctx, root, dir); err == nil {
			t.Errorf("Stat(%q)=nil err; want eviction for an explicit (non-diskMiss) removal", dir)
		}
	})
}
