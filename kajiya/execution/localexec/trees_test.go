// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	iradix "github.com/hashicorp/go-immutable-radix/v2"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

// makeTrie wraps KajiyaDirectory entries in an already-keyed DirectoryTrie.
// Tests use the same convention as treeToTrie: "" is the root key, and every
// non-root directory key has a trailing slash.
func makeTrie(kds map[string]*model.KajiyaDirectory) *model.DirectoryTrie {
	tx := iradix.New[*model.KajiyaDirectory]().Txn()
	for path, kd := range kds {
		tx.Insert([]byte(path), kd)
	}
	return tx.Commit()
}

func newTreeRepoForTest(t *testing.T, cas *blobstore.ContentAddressableStorage) *TreeRepository {
	t.Helper()
	repo, err := newTreeRepository(filepath.Join(t.TempDir(), "trees"), cas)
	if err != nil {
		t.Fatalf("newTreeRepository: %v", err)
	}
	return repo
}

func TestTreeRepository_MaterializesMissing(t *testing.T) {
	cas := newCASForMerkle(t)
	helloD := putFile(t, cas, []byte("hello"))

	kd := &model.KajiyaDirectory{
		Digest: digest.FromBlob([]byte("dir-1")),
		Files: []model.KajiyaFile{
			{Name: "hello.txt", Digest: helloD, UnixMode: 0o644},
		},
		UnixMode: 0o755,
	}
	trie := makeTrie(map[string]*model.KajiyaDirectory{"": kd})

	repo := newTreeRepoForTest(t, cas)
	if err := repo.EnsureDirectory(trie); err != nil {
		t.Fatalf("EnsureDirectory: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(repo.Path(kd.Digest), "hello.txt"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "hello" {
		t.Errorf("hello.txt = %q, want \"hello\"", got)
	}
}

// TestTreeRepository_SkipsExisting pre-creates the materialization target
// directory with a sentinel mtime; EnsureDirectory must trust it and leave
// it unchanged rather than tearing it down and re-materializing.
func TestTreeRepository_SkipsExisting(t *testing.T) {
	cas := newCASForMerkle(t)
	kd := &model.KajiyaDirectory{
		Digest:   digest.FromBlob([]byte("dir-skips")),
		UnixMode: 0o755,
	}
	trie := makeTrie(map[string]*model.KajiyaDirectory{"": kd})

	repo := newTreeRepoForTest(t, cas)
	target := repo.Path(kd.Digest)
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	// Drop a sentinel inside that should survive if EnsureDirectory decides
	// the directory is already materialized.
	sentinel := filepath.Join(target, "DO_NOT_TOUCH")
	if err := os.WriteFile(sentinel, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	want := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(sentinel, want, want); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	if err := repo.EnsureDirectory(trie); err != nil {
		t.Fatalf("EnsureDirectory: %v", err)
	}
	fi, err := os.Lstat(sentinel)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got := fi.ModTime().UTC(); !got.Equal(want) {
		t.Errorf("sentinel mtime = %v, want %v (directory was re-materialized)", got, want)
	}
}

// TestTreeRepository_ConcurrentSameDigest races N goroutines calling
// EnsureDirectory for the same trie. The singleflight guard should keep
// them all from stepping on each other; assert that nobody errors and the
// final on-disk state is consistent.
func TestTreeRepository_ConcurrentSameDigest(t *testing.T) {
	cas := newCASForMerkle(t)
	helloD := putFile(t, cas, []byte("hello"))
	kd := &model.KajiyaDirectory{
		Digest: digest.FromBlob([]byte("dir-concurrent")),
		Files: []model.KajiyaFile{
			{Name: "hello.txt", Digest: helloD, UnixMode: 0o644},
		},
		UnixMode: 0o755,
	}
	trie := makeTrie(map[string]*model.KajiyaDirectory{"": kd})

	repo := newTreeRepoForTest(t, cas)
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func() {
			defer wg.Done()
			errs[i] = repo.EnsureDirectory(trie)
		}()
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: EnsureDirectory: %v", i, err)
		}
	}
	got, err := os.ReadFile(filepath.Join(repo.Path(kd.Digest), "hello.txt"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "hello" {
		t.Errorf("hello.txt = %q, want \"hello\"", got)
	}
}

// TestTreeRepository_ErrorRemovesTempDir forces materialization to fail by
// pointing the directory at a file digest that isn't in the CAS, then
// asserts that the failure cleanup removed the temp directory rather than
// leaving an orphan.
func TestTreeRepository_ErrorRemovesTempDir(t *testing.T) {
	cas := newCASForMerkle(t)
	missing := digest.FromBlob([]byte("never uploaded"))
	kd := &model.KajiyaDirectory{
		Digest: digest.FromBlob([]byte("dir-error")),
		Files: []model.KajiyaFile{
			{Name: "missing.txt", Digest: missing, UnixMode: 0o644},
		},
		UnixMode: 0o755,
	}
	trie := makeTrie(map[string]*model.KajiyaDirectory{"": kd})

	repo := newTreeRepoForTest(t, cas)
	err := repo.EnsureDirectory(trie)
	if err == nil {
		t.Fatal("EnsureDirectory succeeded; want error from missing blob")
	}
	var mbe *blobstore.MissingBlobsError
	if !errors.As(err, &mbe) {
		t.Errorf("error = %v, want one wrapping *MissingBlobsError", err)
	}

	// Walk the baseDir and assert no leftover temp directories remain.
	// MkdirTemp uses a "*"-suffixed pattern, so leftover dirs would have a
	// numeric basename rather than a 64-char hex digest.
	entries, err := os.ReadDir(repo.baseDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if len(name) == 2 {
			// Shard subdirectory; expected.
			continue
		}
		if len(name) != 64 || !isHexString(name) {
			t.Errorf("orphan temp dir in baseDir: %s", name)
		}
	}
}

func isHexString(s string) bool {
	for i := range s {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return !strings.ContainsRune(s, ' ')
}
