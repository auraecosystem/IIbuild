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

// preferredOrder returns the server indices to try for blob d: the recorded
// producing server first (when known and in range), then the rest in order.
// With no hint (or a stale one) it returns the natural order, i.e. today's
// try-each. n is the number of servers.
func preferredOrder(producers *BlobProducers, d digest.Digest, n int) []int {
	order := make([]int, 0, n)
	pref, ok := producers.lookup(d)
	if ok && pref >= 0 && pref < n {
		order = append(order, pref)
	} else {
		pref = -1
	}
	for i := range n {
		if i != pref {
			order = append(order, i)
		}
	}
	return order
}

// shardedCacheStore is the reapi layer of a build cache backed by N isolated
// REAPI servers that do not share a CAS or action cache.
//
// Action results are routed by action digest to stores[shard(d)], so a result
// is always read from the same server that ran (and stored) the action. Blob
// reads route to the producing server when known (see BlobProducers), else try
// each server in turn.
type shardedCacheStore struct {
	stores    []cachestore.CacheStore
	weights   []int
	producers *BlobProducers
}

func newShardedCacheStore(clients []*reapi.Client, producers *BlobProducers) cachestore.CacheStore {
	stores := make([]cachestore.CacheStore, len(clients))
	for i, c := range clients {
		stores[i] = c.CacheStore()
	}
	return shardedCacheStore{stores: stores, weights: reapi.ClientWeights(clients), producers: producers}
}

func (s shardedCacheStore) String() string {
	return fmt.Sprintf("sharded-cachestore:reapi n=%d", len(s.stores))
}

// shardIndex returns the server index that owns action digest d. With no weights
// (or a length mismatch) it falls back to an even split over the stores.
func (s shardedCacheStore) shardIndex(d digest.Digest) int {
	if len(s.weights) == len(s.stores) {
		return reapi.WeightedShardIndex(d, s.weights)
	}
	return reapi.ShardIndex(d, len(s.stores))
}

// store routes an action digest to its owning server's cache store.
func (s shardedCacheStore) store(d digest.Digest) cachestore.CacheStore {
	return s.stores[s.shardIndex(d)]
}

// GetActionResult routes by action digest to the owning server. On a hit it
// records every output blob of the result as living on that server, so later
// reads of those blobs skip the try-each.
func (s shardedCacheStore) GetActionResult(ctx context.Context, d digest.Digest) (*rpb.ActionResult, error) {
	idx := s.shardIndex(d)
	ar, err := s.stores[idx].GetActionResult(ctx, d)
	if err == nil {
		s.producers.recordResult(ar, idx)
	}
	return ar, err
}

// SetActionResult routes by action digest to the owning server.
func (s shardedCacheStore) SetActionResult(ctx context.Context, d digest.Digest, ar *rpb.ActionResult) error {
	return s.store(d).SetActionResult(ctx, d, ar)
}

// keepErr picks the error to keep when probing shards in turn. A transient
// backend error (anything that is not a plain NotFound) is more meaningful than
// a miss and must not be masked by a later shard's NotFound: hashfs retries on a
// transient error but treats NotFound as a definitive cache miss. It keeps the
// first non-NotFound error, else the most recent error.
func keepErr(best, err error) error {
	if best != nil && !isNotExist(best) {
		return best
	}
	return err
}

// GetContent reads a blob by content digest, trying the producing server first.
func (s shardedCacheStore) GetContent(ctx context.Context, d digest.Digest, fname string) ([]byte, error) {
	var err error
	for _, i := range preferredOrder(s.producers, d, len(s.stores)) {
		b, e := s.stores[i].GetContent(ctx, d, fname)
		if e == nil {
			return b, nil
		}
		err = keepErr(err, e)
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

// HasContent reports whether any server has the blob, trying the producing
// server first.
func (s shardedCacheStore) HasContent(ctx context.Context, d digest.Digest) bool {
	for _, i := range preferredOrder(s.producers, d, len(s.stores)) {
		if s.stores[i].HasContent(ctx, d) {
			return true
		}
	}
	return false
}

// Source returns a blob source that reads from the producing server when known,
// else from whichever server has the blob.
func (s shardedCacheStore) Source(ctx context.Context, d digest.Digest, fname string) blob.Source {
	return shardedSource{stores: s.stores, producers: s.producers, d: d, fname: fname}
}

type shardedSource struct {
	stores    []cachestore.CacheStore
	producers *BlobProducers
	d         digest.Digest
	fname     string
}

func (s shardedSource) Open(ctx context.Context) (io.ReadCloser, error) {
	var err error
	for _, i := range preferredOrder(s.producers, s.d, len(s.stores)) {
		src := s.stores[i].Source(ctx, s.d, s.fname)
		if src == nil {
			continue
		}
		r, e := src.Open(ctx)
		if e == nil {
			return r, nil
		}
		err = keepErr(err, e)
	}
	if err == nil {
		err = fmt.Errorf("no reapi source for %q %v", s.fname, s.d)
	}
	return nil, err
}

func (s shardedSource) String() string {
	return fmt.Sprintf("sharded-cache %s for %s", s.d, s.fname)
}
