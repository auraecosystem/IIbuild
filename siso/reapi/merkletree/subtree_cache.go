// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package merkletree

import (
	"encoding/binary"
	"sync"
	"sync/atomic"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/cespare/xxhash/v2"

	"go.chromium.org/build/siso/reapi/digest"
)

// SubtreeCache memoizes Directory digests by their fully-canonical
// children content. Two Directory protos with byte-identical (sorted
// Files, sorted Symlinks, sorted Directories) tuples have identical
// proto serialization and identical SHA256 digests, so the cache can
// be safely shared across MerkleTree builds for distinct actions.
//
// Implementation notes
//
// The cache key is a 64-bit xxhash over the canonical children
// content. Map[uint64] avoids the per-lookup ~3KB string allocation
// that an earlier string-keyed implementation produced (~33 GB of
// allocator churn over a chrome cache-warm build, +4 GB resident
// for the keys themselves). Hash collisions on 64 bits with our
// ~1M unique entries are ~10^-7 per build; if a collision occurred
// it would compute a wrong action_digest, which RBE would treat as
// a cache miss and re-execute the action, producing the correct
// outputs. So the consequence of an unlucky collision is a single
// wasted action, not a build correctness failure.
//
// Reads dominate (~17:1 read:write on a chrome cache-warm build).
// Sharding the underlying map across 64 shards with one mutex per
// shard reduces contention on the hot lookup path; ~96-core
// workstations were spending measurable wall on a single RWMutex
// in the unsharded version.
type SubtreeCache struct {
	shards [cacheShards]subtreeShard

	hits, misses, lookups atomic.Int64
}

const cacheShards = 64

type subtreeShard struct {
	mu sync.RWMutex
	m  map[uint64]subtreeEntry
}

type subtreeEntry struct {
	dig  *rpb.Digest
	data digest.Data
}

// NewSubtreeCache returns an empty subtree cache.
func NewSubtreeCache() *SubtreeCache {
	c := &SubtreeCache{}
	for i := range c.shards {
		c.shards[i].m = make(map[uint64]subtreeEntry, 256)
	}
	return c
}

// Stats returns counters for observability.
func (c *SubtreeCache) Stats() (hits, misses, lookups int64) {
	if c == nil {
		return 0, 0, 0
	}
	return c.hits.Load(), c.misses.Load(), c.lookups.Load()
}

// fingerprint computes a 64-bit xxhash over a directory's children,
// suitable as a SubtreeCache key. The directory's
// Files / Symlinks / Directories MUST already be sorted by name;
// buildTree does that before consulting the cache. Every field that
// affects the directory's proto serialization (and therefore its
// digest) must contribute to the fingerprint, otherwise two distinct
// directories could falsely cache-hit each other.
func fingerprint(d *rpb.Directory) uint64 {
	h := xxhash.New()
	var buf [8]byte
	for _, f := range d.Files {
		h.WriteString("F")
		h.WriteString(f.Name)
		h.Write([]byte{0})
		if f.Digest != nil {
			h.WriteString(f.Digest.Hash)
			binary.LittleEndian.PutUint64(buf[:], uint64(f.Digest.SizeBytes))
			h.Write(buf[:])
		}
		if f.IsExecutable {
			h.WriteString("x")
		}
		h.Write([]byte{'\n'})
	}
	for _, s := range d.Symlinks {
		h.WriteString("S")
		h.WriteString(s.Name)
		h.Write([]byte{0})
		h.WriteString(s.Target)
		h.Write([]byte{'\n'})
	}
	for _, dn := range d.Directories {
		h.WriteString("D")
		h.WriteString(dn.Name)
		h.Write([]byte{0})
		if dn.Digest != nil {
			h.WriteString(dn.Digest.Hash)
			binary.LittleEndian.PutUint64(buf[:], uint64(dn.Digest.SizeBytes))
			h.Write(buf[:])
		}
		h.Write([]byte{'\n'})
	}
	return h.Sum64()
}

// get returns a cached digest for the given directory's content, if
// any. The directory MUST already be sorted (buildTree guarantees
// this).
func (c *SubtreeCache) get(d *rpb.Directory) (subtreeEntry, bool) {
	if c == nil {
		return subtreeEntry{}, false
	}
	c.lookups.Add(1)
	k := fingerprint(d)
	sh := &c.shards[k%cacheShards]
	sh.mu.RLock()
	e, ok := sh.m[k]
	sh.mu.RUnlock()
	if ok {
		c.hits.Add(1)
	} else {
		c.misses.Add(1)
	}
	return e, ok
}

// put stores a digest for the given directory's content. Last writer
// wins; harmless because all writers compute the same digest from
// the same content.
func (c *SubtreeCache) put(d *rpb.Directory, dig *rpb.Digest, data digest.Data) {
	if c == nil {
		return
	}
	k := fingerprint(d)
	sh := &c.shards[k%cacheShards]
	sh.mu.Lock()
	sh.m[k] = subtreeEntry{dig: dig, data: data}
	sh.mu.Unlock()
}

// defaultCache is consulted by buildTree when MerkleTree.subtreeCache
// is nil. Set once at process startup by the build coordinator under
// the merkle-cache experiment, so that all merkletree.New callers
// (including ones that don't know about caching) share the same
// memo. Atomic so the setter doesn't race with concurrent reads in
// build goroutines.
var defaultCache atomic.Pointer[SubtreeCache]

// SetDefaultCache installs c as the cache used by every MerkleTree
// that wasn't constructed with NewWithCache. Pass nil to disable.
func SetDefaultCache(c *SubtreeCache) {
	defaultCache.Store(c)
}
