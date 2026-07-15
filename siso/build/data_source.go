// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/blob"
	"go.chromium.org/build/siso/build/cachestore"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/reapi"
)

func NewDataSource(ctx context.Context, credential cred.Cred, localCacheEnable bool, cacheDir string, reapiClients []*reapi.Client) DataSource {
	layeredCache := NewLayeredCache()
	if localCacheEnable {
		cache, err := NewLocalCache(cacheDir)
		if err != nil {
			clog.Warningf(ctx, "failed to create local cache - no local cache enabled: %v", err)
		} else {
			layeredCache.AddLayer(cache)
			cache.GarbageCollectIfRequired(ctx)
		}
	}
	var ds DataSource
	ds.Clients = reapiClients
	if len(reapiClients) > 0 {
		ds.Client = reapiClients[0]
		// Shared hint map so blob reads go straight to the producing server
		// instead of trying each. Populated on cache hits (shardedCacheStore)
		// and after fresh remote runs (Builder); read here and in the cache.
		ds.Producers = &BlobProducers{}
		layeredCache.AddLayer(newShardedCacheStore(reapiClients, ds.Producers))
	}
	ds.Cache = layeredCache
	return ds
}

// DataSource provides access to build data, potentially from a local cache or
// one or more remote reapi clients (one per sharded REAPI server).
type DataSource struct {
	Cache cachestore.CacheStore
	// Client is the primary reapi client (Clients[0]), used for non-action
	// traffic (capability negotiation, project id, ...).
	Client *reapi.Client
	// Clients holds one client per sharded REAPI server. With a single server
	// this is a one-element slice ([Client]). Blob reads try each in turn.
	Clients []*reapi.Client
	// Producers maps a blob content digest to the server that produced it, so a
	// read can skip the try-each. Shared (by pointer) with the sharded cache
	// store; nil when no reapi is configured.
	Producers *BlobProducers
}

// clients returns the effective client list: Clients if set, else [Client].
func (ds DataSource) clients() []*reapi.Client {
	if len(ds.Clients) > 0 {
		return ds.Clients
	}
	if ds.Client != nil {
		return []*reapi.Client{ds.Client}
	}
	return nil
}

// Close closes the underlying reapi clients, if any.
func (ds DataSource) Close(ctx context.Context) error {
	var firstErr error
	for _, c := range ds.clients() {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// DigestData creates a new blob.Data from the given digest and filename,
// using the DataSource to retrieve the actual data.
func (ds DataSource) DigestData(ctx context.Context, d digest.Digest, fname string) blob.Data {
	return blob.NewData(ds.Source(ctx, d, fname), d)
}

// Source returns a blob.Source for the given digest and filename.
func (ds DataSource) Source(_ context.Context, d digest.Digest, fname string) blob.Source {
	return source{
		dataSource: ds,
		d:          d,
		fname:      fname,
	}
}

type source struct {
	dataSource DataSource
	d          digest.Digest
	fname      string
}

func (s source) Open(ctx context.Context) (io.ReadCloser, error) {
	var r io.ReadCloser
	var err error
	if s.dataSource.Cache != nil {
		src := s.dataSource.Cache.Source(ctx, s.d, s.fname)
		if src != nil {
			r, err = src.Open(ctx)
			if err == nil {
				return r, nil
			}
		}
		// fallback
	}
	// Try the producing server first if known, else fall through to try-each.
	// This loop is only reached when the cache layer (which is also hint-aware)
	// already failed, so it is a rare tail path.
	clients := s.dataSource.clients()
	for _, i := range preferredOrder(s.dataSource.Producers, s.d, len(clients)) {
		r, e := clients[i].GetReader(ctx, s.d, s.fname)
		if e == nil {
			return r, nil
		}
		err = keepErr(err, e)
		// fallback
	}
	// ctx may be deadline exceeded or canceled.
	// if so, return such error.
	// DeadlineExceeded would trigger retry in hashfs flush.
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	// siso process runs at some directory, but
	// s.fname may not be relative to the working directory.
	// Actually, it is workspace relative if it is created by
	// *Cmd.entriesFromResult, and failed to open as such path
	// doesn't exist. return with better error message.
	if !filepath.IsAbs(s.fname) {
		return nil, fmt.Errorf("failed to fetch source %v for %q: %w", s.d, s.fname, err)
	}
	// no reapi configured. use local file?
	f, err := os.Open(s.fname)
	return f, err
}

func (s source) String() string {
	return fmt.Sprintf("dataSource:%s", s.fname)
}
