// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/reapi/reapitest"
)

// putDir uploads a Directory proto to the fake CAS and returns its digest.
func putDir(t *testing.T, fake *reapitest.Fake, dir *rpb.Directory) digest.Digest {
	t.Helper()
	b, err := proto.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	d, err := fake.CAS.Put(digest.SHA256, b)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// testTree is a 3-level tree in the fake CAS: root -> {a, b}, both a and b
// reference a shared subtree, b additionally has an empty directory and a
// symlink, and the root holds one blob above the batch threshold.
type testTree struct {
	root  digest.Digest
	large digest.Digest // the one blob above batchByteThreshold
	files []digest.Digest
	// dirs holds all non-empty directory digests (the empty directory is
	// the empty blob and never lands on disk).
	dirs []digest.Digest
	want TreeStats
}

func buildTestTree(t *testing.T, fake *reapitest.Fake) *testTree {
	t.Helper()
	tree := &testTree{}
	putFile := func(name string) *rpb.FileNode {
		content := []byte("content of " + name)
		d, err := fake.CAS.Put(digest.SHA256, content)
		if err != nil {
			t.Fatal(err)
		}
		tree.files = append(tree.files, d)
		tree.want.Files++
		tree.want.Bytes += d.SizeBytes
		return &rpb.FileNode{Name: name, Digest: d.Proto()}
	}
	addDir := func(dir *rpb.Directory) digest.Digest {
		d := putDir(t, fake, dir)
		tree.dirs = append(tree.dirs, d)
		tree.want.Dirs++
		return d
	}

	shared := &rpb.Directory{}
	for i := range 10 {
		shared.Files = append(shared.Files, putFile(fmt.Sprintf("shared%d", i)))
	}
	sharedD := addDir(shared)

	emptyD := putDir(t, fake, &rpb.Directory{})
	tree.want.Dirs++

	a := &rpb.Directory{
		Directories: []*rpb.DirectoryNode{{Name: "shared", Digest: sharedD.Proto()}},
	}
	for i := range 15 {
		a.Files = append(a.Files, putFile(fmt.Sprintf("a%d", i)))
	}
	aD := addDir(a)

	b := &rpb.Directory{
		Directories: []*rpb.DirectoryNode{
			{Name: "shared", Digest: sharedD.Proto()},
			{Name: "empty", Digest: emptyD.Proto()},
		},
		Symlinks: []*rpb.SymlinkNode{{Name: "link", Target: "../a/a0"}},
	}
	for i := range 15 {
		b.Files = append(b.Files, putFile(fmt.Sprintf("b%d", i)))
	}
	bD := addDir(b)

	// One blob above batchByteThreshold: fetched via ByteStream, not the
	// batcher.
	largeContent := bytes.Repeat([]byte("large-blob-content-"), 80000)
	if len(largeContent) <= batchByteThreshold {
		t.Fatalf("large test blob too small: %d", len(largeContent))
	}
	largeD, err := fake.CAS.Put(digest.SHA256, largeContent)
	if err != nil {
		t.Fatal(err)
	}
	tree.large = largeD
	tree.files = append(tree.files, largeD)
	tree.want.Files++
	tree.want.Bytes += largeD.SizeBytes

	root := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "large.bin", Digest: largeD.Proto()},
			putFile("root0"),
			putFile("root1"),
		},
		Directories: []*rpb.DirectoryNode{
			{Name: "a", Digest: aD.Proto()},
			{Name: "b", Digest: bD.Proto()},
		},
	}
	tree.root = addDir(root)
	return tree
}

func checkTreeOnDisk(t *testing.T, store *Store, tree *testTree) {
	t.Helper()
	for _, d := range tree.files {
		if !store.Contains(d.Hash) {
			t.Errorf("file blob %s not in store after walk", d)
		}
	}
	for _, d := range tree.dirs {
		if !store.Contains(d.Hash) {
			t.Errorf("directory blob %s not in store after walk", d)
		}
	}
}

func TestPrefetchTreeFetchesAll(t *testing.T) {
	ctx := t.Context()
	store, fake, rpcs := newRemoteStore(t, 2*time.Millisecond)
	tree := buildTestTree(t, fake)
	rpcs.Store(0)

	stats, err := store.PrefetchTree(ctx, tree.root)
	if err != nil {
		t.Fatalf("PrefetchTree: %v", err)
	}
	if got, want := stats, tree.want; got != want {
		t.Errorf("stats=%+v; want %+v", got, want)
	}
	checkTreeOnDisk(t, store, tree)

	// Directory protos must ride the same batches as file content; one RPC
	// per directory alone would already be 5.
	if got := rpcs.Load(); got > 8 {
		t.Errorf("rpcs=%d for %d blobs; want <= 8 (directories not batching with files?)", got, len(tree.files)+len(tree.dirs))
	}
}

func TestPrefetchTreeWarmNoop(t *testing.T) {
	ctx := t.Context()
	store, fake, rpcs := newRemoteStore(t, 2*time.Millisecond)
	tree := buildTestTree(t, fake)

	if _, err := store.PrefetchTree(ctx, tree.root); err != nil {
		t.Fatalf("PrefetchTree (cold): %v", err)
	}
	rpcs.Store(0)

	stats, err := store.PrefetchTree(ctx, tree.root)
	if err != nil {
		t.Fatalf("PrefetchTree (warm): %v", err)
	}
	if got, want := stats, tree.want; got != want {
		t.Errorf("warm stats=%+v; want %+v", got, want)
	}
	if got := rpcs.Load(); got != 0 {
		t.Errorf("rpcs=%d on warm walk; want 0", got)
	}
}

func TestPrefetchMaxFileSize(t *testing.T) {
	ctx := t.Context()
	store, fake, _ := newRemoteStore(t, 0)
	store.SetPrefetchMaxFileSize(100)

	big, err := fake.CAS.Put(digest.SHA256, bytes.Repeat([]byte("x"), 200))
	if err != nil {
		t.Fatal(err)
	}
	small, err := fake.CAS.Put(digest.SHA256, []byte("small blob"))
	if err != nil {
		t.Fatal(err)
	}

	if err := store.Prefetch(ctx, big.Hash, big.SizeBytes); err != nil {
		t.Fatalf("Prefetch(big): %v", err)
	}
	if store.Contains(big.Hash) {
		t.Errorf("blob over the prefetch limit was fetched")
	}
	if err := store.Prefetch(ctx, small.Hash, small.SizeBytes); err != nil {
		t.Fatalf("Prefetch(small): %v", err)
	}
	if !store.Contains(small.Hash) {
		t.Errorf("blob under the prefetch limit was not fetched")
	}

	// On-demand reads ignore the prefetch limit.
	if _, err := store.FilePath(ctx, big.Hash, big.SizeBytes); err != nil {
		t.Fatalf("FilePath(big): %v", err)
	}
	if !store.Contains(big.Hash) {
		t.Errorf("blob over the prefetch limit not fetched on demand")
	}
}

func TestPrefetchTreeMaxFileSize(t *testing.T) {
	ctx := t.Context()
	store, fake, _ := newRemoteStore(t, 2*time.Millisecond)
	tree := buildTestTree(t, fake)
	store.SetPrefetchMaxFileSize(int64(batchByteThreshold))

	stats, err := store.PrefetchTree(ctx, tree.root)
	if err != nil {
		t.Fatalf("PrefetchTree: %v", err)
	}
	want := tree.want
	want.Files--
	want.Bytes -= tree.large.SizeBytes
	want.Skipped = 1
	if got := stats; got != want {
		t.Errorf("stats=%+v; want %+v", got, want)
	}
	if store.Contains(tree.large.Hash) {
		t.Errorf("blob over the prefetch limit was fetched by the walk")
	}
	for _, d := range tree.files {
		if d == tree.large {
			continue
		}
		if !store.Contains(d.Hash) {
			t.Errorf("file blob %s not in store after walk", d)
		}
	}
}

func TestPrefetchTreeCancel(t *testing.T) {
	store, fake, _ := newRemoteStore(t, 20*time.Millisecond)

	root := &rpb.Directory{}
	for i := range 30 {
		dir := &rpb.Directory{}
		for j := range 20 {
			content := fmt.Appendf(nil, "cancel blob %d/%d", i, j)
			d, err := fake.CAS.Put(digest.SHA256, content)
			if err != nil {
				t.Fatal(err)
			}
			dir.Files = append(dir.Files, &rpb.FileNode{Name: fmt.Sprintf("f%d", j), Digest: d.Proto()})
		}
		dd := putDir(t, fake, dir)
		root.Directories = append(root.Directories, &rpb.DirectoryNode{Name: fmt.Sprintf("d%d", i), Digest: dd.Proto()})
	}
	rootD := putDir(t, fake, root)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := store.PrefetchTree(ctx, rootD)
		done <- err
	}()
	// Let the walk get past the root before canceling.
	time.Sleep(80 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("PrefetchTree returned %v; want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PrefetchTree did not return after cancel")
	}
}

func TestPrefetchTreeMissingBlob(t *testing.T) {
	ctx := t.Context()
	store, fake, _ := newRemoteStore(t, 0)

	good := &rpb.Directory{}
	var files []digest.Digest
	for i := range 5 {
		content := fmt.Appendf(nil, "good blob %d", i)
		d, err := fake.CAS.Put(digest.SHA256, content)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, d)
		good.Files = append(good.Files, &rpb.FileNode{Name: fmt.Sprintf("f%d", i), Digest: d.Proto()})
	}
	goodD := putDir(t, fake, good)
	dangling := digest.SHA256.FromBytes([]byte("this directory proto was never uploaded"))
	rootD := putDir(t, fake, &rpb.Directory{
		Directories: []*rpb.DirectoryNode{
			{Name: "good", Digest: goodD.Proto()},
			{Name: "gone", Digest: dangling.Proto()},
		},
	})

	stats, err := store.PrefetchTree(ctx, rootD)
	if err != nil {
		t.Fatalf("PrefetchTree: %v", err)
	}
	if stats.Errors == 0 {
		t.Errorf("stats.Errors=0; want > 0 for the dangling directory")
	}
	if got, want := stats.Dirs, int64(2); got != want {
		t.Errorf("stats.Dirs=%d; want %d", got, want)
	}
	for _, d := range files {
		if !store.Contains(d.Hash) {
			t.Errorf("file blob %s not in store after walk", d)
		}
	}
	if !store.Contains(goodD.Hash) {
		t.Errorf("directory blob %s not in store after walk", goodD)
	}
}
