// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"bytes"
	"context"
	"io"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/blob"
	"go.chromium.org/build/siso/build/cachestore"
	"go.chromium.org/build/siso/reapi"
)

// fakeStore is a cachestore.CacheStore whose blobs are held in-memory.
type fakeStore struct {
	idx     int // reported via GetActionResult.ExitCode, to check routing
	content map[digest.Digest][]byte
	reads   int // GetContent/HasContent calls, to check routing skips servers
	// getErr, when set, is returned by GetContent/Source instead of a miss,
	// to simulate a transient backend outage on a specific server.
	getErr error
}

func notFound() error { return status.Error(codes.NotFound, "not found") }

func (s *fakeStore) GetActionResult(_ context.Context, d digest.Digest) (*rpb.ActionResult, error) {
	return &rpb.ActionResult{ExitCode: int32(s.idx)}, nil
}
func (s *fakeStore) SetActionResult(context.Context, digest.Digest, *rpb.ActionResult) error {
	return nil
}
func (s *fakeStore) GetContent(_ context.Context, d digest.Digest, _ string) ([]byte, error) {
	s.reads++
	if s.getErr != nil {
		return nil, s.getErr
	}
	if b, ok := s.content[d]; ok {
		return b, nil
	}
	return nil, notFound()
}
func (s *fakeStore) SetContent(_ context.Context, d digest.Digest, _ string, content []byte) error {
	if s.content == nil {
		s.content = map[digest.Digest][]byte{}
	}
	s.content[d] = content
	return nil
}
func (s *fakeStore) HasContent(_ context.Context, d digest.Digest) bool {
	s.reads++
	_, ok := s.content[d]
	return ok
}
func (s *fakeStore) Source(_ context.Context, d digest.Digest, fname string) blob.Source {
	return fakeSource{s: s, d: d}
}

// fakeSource opens from its fakeStore, honoring getErr and content like
// GetContent, so shardedSource.Open's fallback ordering can be tested.
type fakeSource struct {
	s *fakeStore
	d digest.Digest
}

func (fs fakeSource) Open(context.Context) (io.ReadCloser, error) {
	fs.s.reads++
	if fs.s.getErr != nil {
		return nil, fs.s.getErr
	}
	if b, ok := fs.s.content[fs.d]; ok {
		return io.NopCloser(bytes.NewReader(b)), nil
	}
	return nil, notFound()
}
func (fs fakeSource) String() string { return "fakeSource" }

func TestShardedCacheStoreRoutesActionResult(t *testing.T) {
	ctx := t.Context()
	const n = 3
	stores := make([]cachestore.CacheStore, n)
	for i := range stores {
		stores[i] = &fakeStore{idx: i}
	}
	s := shardedCacheStore{stores: stores}

	for i := range 100 {
		d := digest.Digest{Hash: hashOf(i), SizeBytes: int64(i)}
		ar, err := s.GetActionResult(ctx, d)
		if err != nil {
			t.Fatalf("GetActionResult(%v): %v", d, err)
		}
		if got, want := int(ar.GetExitCode()), reapi.ShardIndex(d, n); got != want {
			t.Errorf("action %v routed to store %d, want %d", d, got, want)
		}
	}
}

func TestShardedCacheStoreGetContentTriesEach(t *testing.T) {
	ctx := t.Context()
	d := digest.Digest{Hash: hashOf(1), SizeBytes: 5}
	want := []byte("hello")
	// Only the last store has the blob; earlier ones return NotFound.
	s := shardedCacheStore{stores: []cachestore.CacheStore{
		&fakeStore{idx: 0},
		&fakeStore{idx: 1},
		&fakeStore{idx: 2, content: map[digest.Digest][]byte{d: want}},
	}}
	got, err := s.GetContent(ctx, d, "blob")
	if err != nil {
		t.Fatalf("GetContent: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("GetContent = %q, want %q", got, want)
	}

	// Missing on every server returns an error.
	missing := digest.Digest{Hash: hashOf(999), SizeBytes: 1}
	if _, err := s.GetContent(ctx, missing, "blob"); err == nil {
		t.Errorf("GetContent for missing blob: got nil error, want NotFound")
	}
}

func TestShardedCacheStoreGetContentPreservesTransientError(t *testing.T) {
	ctx := t.Context()
	d := digest.Digest{Hash: hashOf(1), SizeBytes: 5}
	unavailable := status.Error(codes.Unavailable, "backend down")
	// The producer (server 0) is having a transient outage; later servers just
	// don't have the blob. The transient error must not be masked by NotFound.
	f0 := &fakeStore{idx: 0, getErr: unavailable}
	f1 := &fakeStore{idx: 1}
	f2 := &fakeStore{idx: 2}
	producers := &BlobProducers{}
	producers.record(d, 0) // try server 0 first
	s := shardedCacheStore{stores: []cachestore.CacheStore{f0, f1, f2}, producers: producers}

	_, err := s.GetContent(ctx, d, "blob")
	if got := status.Code(err); got != codes.Unavailable {
		t.Errorf("GetContent err code = %v, want Unavailable (transient error masked by later NotFound)", got)
	}
}

func TestShardedSourceOpenPreservesTransientError(t *testing.T) {
	ctx := t.Context()
	d := digest.Digest{Hash: hashOf(2), SizeBytes: 5}
	unavailable := status.Error(codes.Unavailable, "backend down")
	f0 := &fakeStore{idx: 0, getErr: unavailable}
	f1 := &fakeStore{idx: 1}
	producers := &BlobProducers{}
	producers.record(d, 0)
	s := shardedCacheStore{stores: []cachestore.CacheStore{f0, f1}, producers: producers}

	_, err := s.Source(ctx, d, "blob").Open(ctx)
	if got := status.Code(err); got != codes.Unavailable {
		t.Errorf("shardedSource.Open err code = %v, want Unavailable", got)
	}
}

func TestShardedCacheStoreHasContent(t *testing.T) {
	ctx := t.Context()
	d := digest.Digest{Hash: hashOf(2), SizeBytes: 3}
	s := shardedCacheStore{stores: []cachestore.CacheStore{
		&fakeStore{idx: 0},
		&fakeStore{idx: 1, content: map[digest.Digest][]byte{d: []byte("abc")}},
	}}
	if !s.HasContent(ctx, d) {
		t.Errorf("HasContent = false, want true (present on second server)")
	}
	if s.HasContent(ctx, digest.Digest{Hash: hashOf(3)}) {
		t.Errorf("HasContent = true for absent blob, want false")
	}
}

func TestShardedCacheStoreRoutesRecordedBlob(t *testing.T) {
	ctx := t.Context()
	d := digest.Digest{Hash: hashOf(7), SizeBytes: 5}
	want := []byte("hello")
	f0 := &fakeStore{idx: 0}
	f1 := &fakeStore{idx: 1, content: map[digest.Digest][]byte{d: want}}
	producers := &BlobProducers{}
	producers.record(d, 1) // blob lives on server 1
	s := shardedCacheStore{stores: []cachestore.CacheStore{f0, f1}, producers: producers}

	got, err := s.GetContent(ctx, d, "blob")
	if err != nil {
		t.Fatalf("GetContent: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("GetContent = %q, want %q", got, want)
	}
	// The recorded server answered on the first try, so server 0 was skipped.
	if f0.reads != 0 {
		t.Errorf("server 0 got %d reads, want 0 (routed straight to server 1)", f0.reads)
	}
	if f1.reads != 1 {
		t.Errorf("server 1 got %d reads, want 1", f1.reads)
	}
}

func TestShardedCacheStoreFallbackStaleHint(t *testing.T) {
	ctx := t.Context()
	d := digest.Digest{Hash: hashOf(8), SizeBytes: 5}
	want := []byte("world")
	// Hint points at server 0, but the blob is actually on server 1.
	f0 := &fakeStore{idx: 0}
	f1 := &fakeStore{idx: 1, content: map[digest.Digest][]byte{d: want}}
	producers := &BlobProducers{}
	producers.record(d, 0)
	s := shardedCacheStore{stores: []cachestore.CacheStore{f0, f1}, producers: producers}

	got, err := s.GetContent(ctx, d, "blob")
	if err != nil {
		t.Fatalf("GetContent: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("GetContent = %q, want %q (must fall back past a stale hint)", got, want)
	}
	// Wrong guess: server 0 tried first (miss), then server 1 (hit).
	if f0.reads != 1 || f1.reads != 1 {
		t.Errorf("reads = (%d,%d), want (1,1) via fallback", f0.reads, f1.reads)
	}
}

func TestShardedCacheStoreGetActionResultPopulates(t *testing.T) {
	ctx := t.Context()
	const n = 3
	stores := make([]cachestore.CacheStore, n)
	for i := range stores {
		stores[i] = &fakeStore{idx: i}
	}
	producers := &BlobProducers{}
	s := shardedCacheStore{stores: stores, producers: producers}

	// fakeStore.GetActionResult ignores the returned outputs, so drive
	// recordResult through a result we build here to assert population.
	d := digest.Digest{Hash: hashOf(21), SizeBytes: 1}
	idx := reapi.ShardIndex(d, n)
	out := digest.Digest{Hash: hashOf(22), SizeBytes: 9}
	stdout := digest.Digest{Hash: hashOf(23), SizeBytes: 3}
	producers.recordResult(&rpb.ActionResult{
		OutputFiles:  []*rpb.OutputFile{{Path: "o", Digest: out.Proto()}},
		StdoutDigest: stdout.Proto(),
	}, idx)

	// A real GetActionResult call should also not error and keep routing.
	if _, err := s.GetActionResult(ctx, d); err != nil {
		t.Fatalf("GetActionResult: %v", err)
	}

	for _, blobD := range []digest.Digest{out, stdout} {
		got, ok := producers.lookup(blobD)
		if !ok || got != idx {
			t.Errorf("producers.lookup(%v) = (%d,%v), want (%d,true)", blobD, got, ok, idx)
		}
	}
}

func TestPreferredOrder(t *testing.T) {
	d := digest.Digest{Hash: hashOf(4)}
	// No producers: natural order.
	if got, want := preferredOrder(nil, d, 3), []int{0, 1, 2}; !equalInts(got, want) {
		t.Errorf("preferredOrder(nil) = %v, want %v", got, want)
	}
	producers := &BlobProducers{}
	producers.record(d, 2)
	if got, want := preferredOrder(producers, d, 3), []int{2, 0, 1}; !equalInts(got, want) {
		t.Errorf("preferredOrder(hint=2) = %v, want %v", got, want)
	}
	// Stale hint out of range falls back to natural order.
	if got, want := preferredOrder(producers, d, 2), []int{0, 1}; !equalInts(got, want) {
		t.Errorf("preferredOrder(stale hint) = %v, want %v", got, want)
	}
}

func TestBlobProducersRecordLookup(t *testing.T) {
	var p *BlobProducers // nil receiver must be safe
	if _, ok := p.lookup(digest.Digest{Hash: hashOf(1)}); ok {
		t.Errorf("nil lookup returned ok")
	}
	p.record(digest.Digest{Hash: hashOf(1)}, 0) // must not panic

	p = &BlobProducers{}
	d := digest.Digest{Hash: hashOf(1)}
	p.record(d, 1)
	p.record(d, 2) // first writer wins
	if got, ok := p.lookup(d); !ok || got != 1 {
		t.Errorf("lookup = (%d,%v), want (1,true)", got, ok)
	}
	// Zero digest is ignored.
	p.record(digest.Digest{}, 3)
	if _, ok := p.lookup(digest.Digest{}); ok {
		t.Errorf("zero digest was recorded, want ignored")
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hashOf(i int) string {
	const hexdigits = "0123456789abcdef"
	// 64-char lowercase hex string derived from i (deterministic, varied).
	b := make([]byte, 64)
	x := uint64(i)*2654435761 + 1
	for j := range b {
		b[j] = hexdigits[x&0xf]
		x = x*6364136223846793005 + 1442695040888963407
	}
	return string(b)
}
