// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/reapi"
)

type actionCacheMap interface {
	Add(context.Context, string, digest.Digest) error
	List(context.Context, string) iter.Seq2[*rpb.Action, error]
}

// shardedActionCacheMap spreads the server-side action lookup index across the
// sharded REAPI servers. An action's metadata (Action, Command, input tree) is
// uploaded to the shard that owns its digest, so its lookup entry must live on
// the same shard: only that server can materialize the Action proto for
// ListActions. Add therefore routes by action digest, and List fans out across
// every shard and merges the results. With a single server this collapses to a
// one-element list, identical to the previous behavior.
type shardedActionCacheMap struct {
	maps    []actionCacheMap
	weights []int
}

func newShardedActionCacheMap(clients []*reapi.Client) shardedActionCacheMap {
	maps := make([]actionCacheMap, len(clients))
	for i, c := range clients {
		maps[i] = c.ActionCacheMap()
	}
	return shardedActionCacheMap{maps: maps, weights: reapi.ClientWeights(clients)}
}

// shardIndex returns the shard that owns action digest d. With no weights (or a
// length mismatch) it falls back to an even split over the shards.
func (m shardedActionCacheMap) shardIndex(d digest.Digest) int {
	if len(m.weights) == len(m.maps) {
		return reapi.WeightedShardIndex(d, m.weights)
	}
	return reapi.ShardIndex(d, len(m.maps))
}

func (m shardedActionCacheMap) Add(ctx context.Context, lookupKey string, action digest.Digest) error {
	return m.maps[m.shardIndex(action)].Add(ctx, lookupKey, action)
}

func (m shardedActionCacheMap) List(ctx context.Context, lookupKey string) iter.Seq2[*rpb.Action, error] {
	return func(yield func(*rpb.Action, error) bool) {
		for _, sm := range m.maps {
			for action, err := range sm.List(ctx, lookupKey) {
				if !yield(action, err) {
					return
				}
			}
		}
	}
}

// -- experiment implementation using local disk

type localActionCacheMap struct {
	dir string
	// clients holds one reapi client per shard. The lookup index lives on local
	// disk, but each action's metadata was uploaded to the shard that owns its
	// digest, so the Action proto is read back from that shard.
	clients []*reapi.Client
}

func (m localActionCacheMap) Add(ctx context.Context, lookupKey string, action digest.Digest) error {
	if lookupKey == "" {
		return errors.New("lookupkey is empty")
	}
	if action.IsZero() {
		return errors.New("action is zero digest")
	}
	fname := filepath.Join(m.dir, strings.ReplaceAll(lookupKey, "/", "-"), fmt.Sprintf("%s-%d", action.Hash, action.SizeBytes))
	err := os.MkdirAll(filepath.Dir(fname), 0755)
	if err != nil {
		return fmt.Errorf("mkdir for %q: %w", fname, err)
	}
	err = os.WriteFile(fname, nil, 0644)
	if err != nil {
		return fmt.Errorf("add %q in action cache map: %w", action, err)
	}
	return nil
}

func (m localActionCacheMap) List(ctx context.Context, lookupKey string) iter.Seq2[*rpb.Action, error] {
	ctx, span := trace.NewSpan(ctx, "local-action-cache-map-list")
	defer span.Close(nil)

	dname := filepath.Join(m.dir, strings.ReplaceAll(lookupKey, "/", "-"))
	d, err := os.Open(dname)
	if err != nil {
		return func(yield func(*rpb.Action, error) bool) {
			yield(nil, err)
		}
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return func(yield func(*rpb.Action, error) bool) {
			yield(nil, err)
		}
	}
	return func(yield func(*rpb.Action, error) bool) {
		for _, name := range names {
			d, err := digest.Parse(strings.Replace(name, "-", "/", 1))
			if err != nil {
				if !yield(nil, err) {
					return
				}
				continue
			}
			action := &rpb.Action{}
			reClient := m.clients[reapi.ShardIndexClients(d, m.clients)]
			err = reClient.Proto(ctx, d, action)
			if err != nil {
				if !yield(nil, err) {
					return
				}
				continue
			}
			if !yield(action, nil) {
				return
			}
		}
	}

}
