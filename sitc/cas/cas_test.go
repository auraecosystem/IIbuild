// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/reapi/reapitest"
)

func hashOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestPathFor(t *testing.T) {
	t.Parallel()
	s := NewStore("/store", "", nil, nil)
	hash := hashOf([]byte("hello"))
	got, err := s.PathFor(hash)
	if err != nil {
		t.Fatalf("PathFor failed: %v", err)
	}
	if want := filepath.Join("/store", hash[:2], hash[2:]); got != want {
		t.Errorf("PathFor = %q, want %q", got, want)
	}

	// Anything that is not a full lowercase SHA-256 hex string must be
	// rejected: a crafted "hash" would otherwise escape the store root.
	bad := []string{
		"",
		"d",
		"deadbeef",
		hash[:63],
		hash + "0",
		strings.ToUpper(hash),
		"../../../../etc/passwd" + hash,
		hash[:32] + "/" + hash[33:],
		hash[:32] + "\x00" + hash[33:],
	}
	for _, h := range bad {
		if _, err := s.PathFor(h); err == nil {
			t.Errorf("PathFor(%q) should fail", h)
		}
	}
}

func TestFilePathFromMockCAS(t *testing.T) {
	t.Parallel()
	mock := t.TempDir()
	content := []byte("hello mock")
	hash := hashOf(content)
	if err := os.WriteFile(filepath.Join(mock, hash), content, 0644); err != nil {
		t.Fatalf("Failed to populate mock CAS: %v", err)
	}

	s := NewStore(t.TempDir(), mock, nil, nil)
	p, err := s.FilePath(t.Context(), hash, int64(len(content)))
	if err != nil {
		t.Fatalf("FilePath failed: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("Failed to read cached blob: %v", err)
	}
	if string(got) != string(content) {
		t.Errorf("content = %q, want %q", got, content)
	}
	if !s.Contains(hash) {
		t.Errorf("Contains(%s) = false after fetch", hash)
	}
}

func TestFilePathNoSource(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)
	if _, err := s.FilePath(t.Context(), hashOf([]byte("missing")), 7); err == nil {
		t.Errorf("FilePath should fail without local blob and remote client")
	}
}

func TestFilePathSizeMismatchEvicts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := NewStore(root, "", nil, nil)

	content := []byte("full content")
	hash := hashOf(content)
	p, err := s.PathFor(hash)
	if err != nil {
		t.Fatalf("PathFor failed: %v", err)
	}
	// Plant a truncated blob in the store, simulating an interrupted write.
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("Failed to create shard dir: %v", err)
	}
	if err := os.WriteFile(p, content[:3], 0644); err != nil {
		t.Fatalf("Failed to plant truncated blob: %v", err)
	}

	// The fetch fails (no client), but the corrupted file must be gone.
	if _, err := s.FilePath(t.Context(), hash, int64(len(content))); err == nil {
		t.Fatalf("FilePath should fail after evicting corrupted blob")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("corrupted blob still present: %v", err)
	}
}

func TestIngest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := NewStore(root, "", nil, nil)

	content := []byte("local output")
	hash := hashOf(content)
	src := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(src, content, 0644); err != nil {
		t.Fatalf("Failed to write source file: %v", err)
	}

	if err := s.Ingest(filepath.Dir(src), filepath.Base(src), digest.Digest{Hash: hash, SizeBytes: int64(len(content))}); err != nil {
		t.Fatalf("Ingest failed: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("source file still present after Ingest: %v", err)
	}

	p, err := s.FilePath(t.Context(), hash, int64(len(content)))
	if err != nil {
		t.Fatalf("FilePath after Ingest failed: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("Failed to read ingested blob: %v", err)
	}
	if string(got) != string(content) {
		t.Errorf("content = %q, want %q", got, content)
	}
}

// TestIngestRejectsMismatch checks that a source whose bytes do not match the
// registered digest is rejected with a typed error, never published, and
// removed so it cannot shadow the correct content on later reads.
func TestIngestRejectsMismatch(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)

	stale := []byte("stale bytes")
	// A digest for different content, with the same byte length.
	want := digest.Digest{Hash: hashOf([]byte("fresh bytes")), SizeBytes: int64(len(stale))}
	src := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(src, stale, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	err := s.Ingest(filepath.Dir(src), filepath.Base(src), want)
	var mism *DigestMismatchError
	if !errors.As(err, &mism) {
		t.Fatalf("Ingest = %v, want *DigestMismatchError", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("stale source still present after mismatch: %v", err)
	}
	if p, _ := s.PathFor(want.Hash); p != "" {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("stale bytes were published to the store at %s", p)
		}
	}
}

// TestIngestRefreshesMtime checks that Ingest stamps the blob with a fresh
// mtime. The source's old mtime must not carry over, or the store's
// cross-daemon GC would delete a just-ingested blob that still looks old.
func TestIngestRefreshesMtime(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)

	content := []byte("stale-mtime output")
	hash := hashOf(content)
	src := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(src, content, 0644); err != nil {
		t.Fatalf("Failed to write source file: %v", err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(src, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	if err := s.Ingest(filepath.Dir(src), filepath.Base(src), digest.Digest{Hash: hash, SizeBytes: int64(len(content))}); err != nil {
		t.Fatalf("Ingest failed: %v", err)
	}
	p, err := s.PathFor(hash)
	if err != nil {
		t.Fatalf("PathFor: %v", err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat ingested blob: %v", err)
	}
	if age := time.Since(fi.ModTime()); age > time.Hour {
		t.Errorf("ingested blob mtime age = %v, want fresh (< 1h)", age)
	}
}

func TestFilePathFromRemote(t *testing.T) {
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	client := reapitest.New(ctx, t, fakeRE)

	content := []byte("remote blob content")
	d, err := fakeRE.Put(ctx, content)
	if err != nil {
		t.Fatalf("Failed to put blob into fake CAS: %v", err)
	}

	s := NewStore(t.TempDir(), "", client, nil)
	p, err := s.FilePath(ctx, d.Hash, d.SizeBytes)
	if err != nil {
		t.Fatalf("FilePath failed: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("Failed to read fetched blob: %v", err)
	}
	if string(got) != string(content) {
		t.Errorf("content = %q, want %q", got, content)
	}
}

func TestDirectoryFromMockCAS(t *testing.T) {
	ctx := t.Context()
	dirProto := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "a.txt", Digest: &rpb.Digest{Hash: hashOf([]byte("a")), SizeBytes: 1}},
		},
	}
	b, err := proto.Marshal(dirProto)
	if err != nil {
		t.Fatalf("Failed to marshal directory: %v", err)
	}
	mockDir := t.TempDir()
	hash := hashOf(b)
	if err := os.WriteFile(filepath.Join(mockDir, hash), b, 0644); err != nil {
		t.Fatalf("Failed to write mock blob: %v", err)
	}

	// No remote client: the mock directory is the only source, like in
	// the FUSE benchmarks.
	s := NewStore(t.TempDir(), mockDir, nil, nil)
	got, err := s.Directory(ctx, digest.Digest{Hash: hash, SizeBytes: int64(len(b))})
	if err != nil {
		t.Fatalf("Directory from mock CAS failed: %v", err)
	}
	if len(got.Files) != 1 || got.Files[0].Name != "a.txt" {
		t.Errorf("Directory = %v, want one file a.txt", got)
	}
}

func TestDirectory(t *testing.T) {
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	client := reapitest.New(ctx, t, fakeRE)

	dirProto := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "a.txt", Digest: &rpb.Digest{Hash: hashOf([]byte("a")), SizeBytes: 1}},
		},
	}
	b, err := proto.Marshal(dirProto)
	if err != nil {
		t.Fatalf("Failed to marshal directory: %v", err)
	}
	d, err := fakeRE.Put(ctx, b)
	if err != nil {
		t.Fatalf("Failed to put directory into fake CAS: %v", err)
	}

	s := NewStore(t.TempDir(), "", client, nil)
	got, err := s.Directory(ctx, digest.FromProto(d))
	if err != nil {
		t.Fatalf("Directory failed: %v", err)
	}
	if len(got.Files) != 1 || got.Files[0].Name != "a.txt" {
		t.Errorf("Directory = %v, want one file a.txt", got)
	}

	// Second call must be served from the on-disk cache: drop the client.
	s2 := NewStore(s.root, "", nil, nil)
	got2, err := s2.Directory(ctx, digest.FromProto(d))
	if err != nil {
		t.Fatalf("Directory from cache failed: %v", err)
	}
	if len(got2.Files) != 1 || got2.Files[0].Name != "a.txt" {
		t.Errorf("cached Directory = %v, want one file a.txt", got2)
	}
}

func TestFilePathRevalidatesTrackerHit(t *testing.T) {
	t.Parallel()
	mock := t.TempDir()
	content := []byte("gc victim")
	hash := hashOf(content)
	if err := os.WriteFile(filepath.Join(mock, hash), content, 0644); err != nil {
		t.Fatalf("Failed to populate mock CAS: %v", err)
	}

	s := NewStore(t.TempDir(), mock, nil, nil)
	// Revalidate on every hit so the test does not depend on wall time.
	s.trackerRefresh = 0

	p, err := s.FilePath(t.Context(), hash, int64(len(content)))
	if err != nil {
		t.Fatalf("FilePath failed: %v", err)
	}

	// Another daemon's GC unlinks the blob behind our back.
	if err := os.Remove(p); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	// The next FilePath must notice and refetch instead of returning the
	// remembered path of a deleted file.
	p2, err := s.FilePath(t.Context(), hash, int64(len(content)))
	if err != nil {
		t.Fatalf("FilePath after external delete failed: %v", err)
	}
	if got, err := os.ReadFile(p2); err != nil || string(got) != string(content) {
		t.Errorf("blob after refetch: got %q, %v; want %q", got, err, content)
	}
}

func TestTrackerFreshWithinInterval(t *testing.T) {
	t.Parallel()
	tr := newTracker()
	hash := hashOf([]byte("fresh"))
	tr.add(hash)
	if got, want := tr.fresh(hash, time.Minute), true; got != want {
		t.Errorf("fresh(just added, 1m) = %t, want %t", got, want)
	}
	if got, want := tr.fresh(hash, 0), false; got != want {
		t.Errorf("fresh(just added, 0) = %t, want %t", got, want)
	}
	if got, want := tr.fresh("00"+hash[2:], time.Minute), false; got != want {
		t.Errorf("fresh(unknown) = %t, want %t", got, want)
	}
}
