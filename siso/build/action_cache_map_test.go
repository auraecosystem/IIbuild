// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"iter"
	"testing"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/reapi"
)

// fakeActionCacheMap is an in-memory actionCacheMap for one shard. It records
// which action digests were added under each lookup key and, on List, yields an
// Action per stored digest (the digest carried in InputRootDigest as a marker).
type fakeActionCacheMap struct {
	added map[string][]digest.Digest
}

func (m *fakeActionCacheMap) Add(_ context.Context, lookupKey string, action digest.Digest) error {
	if m.added == nil {
		m.added = map[string][]digest.Digest{}
	}
	m.added[lookupKey] = append(m.added[lookupKey], action)
	return nil
}

func (m *fakeActionCacheMap) List(_ context.Context, lookupKey string) iter.Seq2[*rpb.Action, error] {
	return func(yield func(*rpb.Action, error) bool) {
		for _, d := range m.added[lookupKey] {
			if !yield(&rpb.Action{InputRootDigest: d.Proto()}, nil) {
				return
			}
		}
	}
}

func TestShardedActionCacheMapRoutesAddByActionDigest(t *testing.T) {
	ctx := t.Context()
	const n = 3
	fakes := make([]*fakeActionCacheMap, n)
	maps := make([]actionCacheMap, n)
	for i := range fakes {
		fakes[i] = &fakeActionCacheMap{}
		maps[i] = fakes[i]
	}
	m := shardedActionCacheMap{maps: maps}

	// Each action must be added to the shard that owns its digest.
	digs := make([]digest.Digest, 20)
	for i := range digs {
		d := digest.Digest{Hash: hashOf(i), SizeBytes: int64(i)}
		digs[i] = d
		if err := m.Add(ctx, "key", d); err != nil {
			t.Fatalf("Add(%v): %v", d, err)
		}
		want := reapi.ShardIndex(d, n)
		got := fakes[want].added["key"]
		if len(got) == 0 || got[len(got)-1] != d {
			t.Errorf("action %v not added to shard %d", d, want)
		}
	}

	// List fans out across every shard and returns all added actions.
	seen := map[digest.Digest]bool{}
	for action, err := range m.List(ctx, "key") {
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		seen[digest.FromProto(action.GetInputRootDigest())] = true
	}
	for _, d := range digs {
		if !seen[d] {
			t.Errorf("List did not return action %v", d)
		}
	}
	if len(seen) != len(digs) {
		t.Errorf("List returned %d actions, want %d", len(seen), len(digs))
	}
}
