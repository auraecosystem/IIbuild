// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"fmt"
	"io"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/blob"
	"go.chromium.org/build/siso/build/cachestore"
	"go.chromium.org/build/siso/reapi"
)

// shardedCacheStore is the reapi layer of a build cache backed by N isolated
// REAPI servers that do not share a CAS or action cache.
//
// Action results are routed by action digest to clients[shard(d)], so a result
// is always read from the same server that ran (and stored) the action.
// Blob reads route to whichever server has the blob (the producer is unknown),
// so they try each client in turn.
type shardedCacheStore struct {
	stores []cachestore.CacheStore
}

func newShardedCacheStore(clients []*reapi.Client) cachestore.CacheStore {
	stores := make([]cachestore.CacheStore, len(clients))
	for i, c := range clients {
		stores[i] = c.CacheStore()
	}
	return shardedCacheStore{stores: stores}
}

func (s shardedCacheStore) String() string {
	return fmt.Sprintf("sharded-cachestore:reapi n=%d", len(s.stores))
}

// store routes an action digest to its owning server's cache store.
func (s shardedCacheStore) store(d digest.Digest) cachestore.CacheStore {
	return s.stores[reapi.ShardIndex(d, len(s.stores))]
}

// GetActionResult routes by action digest to the owning server.
func (s shardedCacheStore) GetActionResult(ctx context.Context, d digest.Digest) (*rpb.ActionResult, error) {
	return s.store(d).GetActionResult(ctx, d)
}

// SetActionResult routes by action digest to the owning server.
func (s shardedCacheStore) SetActionResult(ctx context.Context, d digest.Digest, ar *rpb.ActionResult) error {
	return s.store(d).SetActionResult(ctx, d, ar)
}

// GetContent reads a blob by content digest. The producing server is unknown,
// so try each server until one has it.
func (s shardedCacheStore) GetContent(ctx context.Context, d digest.Digest, fname string) ([]byte, error) {
	var err error
	for _, store := range s.stores {
		var b []byte
		b, err = store.GetContent(ctx, d, fname)
		if err == nil {
			return b, nil
		}
	}
	return nil, err
}

// SetContent uploads a blob to the primary server. Blobs missing on other
// servers are re-supplied on demand by their UploadAll (FindMissingBlobs).
func (s shardedCacheStore) SetContent(ctx context.Context, d digest.Digest, fname string, content []byte) error {
	if len(s.stores) == 0 {
		return fmt.Errorf("no reapi cache store to set content %q %v", fname, d)
	}
	return s.stores[0].SetContent(ctx, d, fname, content)
}

// HasContent reports whether any server has the blob.
func (s shardedCacheStore) HasContent(ctx context.Context, d digest.Digest) bool {
	for _, store := range s.stores {
		if store.HasContent(ctx, d) {
			return true
		}
	}
	return false
}

// Source returns a blob source that reads from whichever server has the blob.
func (s shardedCacheStore) Source(ctx context.Context, d digest.Digest, fname string) blob.Source {
	return shardedSource{stores: s.stores, d: d, fname: fname}
}

type shardedSource struct {
	stores []cachestore.CacheStore
	d      digest.Digest
	fname  string
}

func (s shardedSource) Open(ctx context.Context) (io.ReadCloser, error) {
	var err error
	for _, store := range s.stores {
		src := store.Source(ctx, s.d, s.fname)
		if src == nil {
			continue
		}
		var r io.ReadCloser
		r, err = src.Open(ctx)
		if err == nil {
			return r, nil
		}
	}
	if err == nil {
		err = fmt.Errorf("no reapi source for %q %v", s.fname, s.d)
	}
	return nil, err
}

func (s shardedSource) String() string {
	return fmt.Sprintf("sharded-cache %s for %s", s.d, s.fname)
}
