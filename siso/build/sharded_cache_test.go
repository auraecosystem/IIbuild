// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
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
}

func notFound() error { return status.Error(codes.NotFound, "not found") }

func (s *fakeStore) GetActionResult(_ context.Context, d digest.Digest) (*rpb.ActionResult, error) {
	return &rpb.ActionResult{ExitCode: int32(s.idx)}, nil
}
func (s *fakeStore) SetActionResult(context.Context, digest.Digest, *rpb.ActionResult) error {
	return nil
}
func (s *fakeStore) GetContent(_ context.Context, d digest.Digest, _ string) ([]byte, error) {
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
	_, ok := s.content[d]
	return ok
}
func (s *fakeStore) Source(context.Context, digest.Digest, string) blob.Source { return nil }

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
