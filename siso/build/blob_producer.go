// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"sync"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
)

// BlobProducers remembers, per blob content digest, which sharded REAPI server
// produced it (the server that ran the action that generated the blob).
//
// With multiple isolated servers a blob read otherwise has to try each server
// in turn until one has it (O(N) wasted RPCs on a local-cache miss). This map
// lets a read go straight to the producing server, falling back to try-each on
// a miss or a stale guess. It is a per-build, in-memory hint: correctness never
// depends on it, so an absent or wrong entry only costs the old try-each.
type BlobProducers struct {
	m sync.Map // digest.Digest -> int (server index)
}

// record notes that blob d lives on server. The first writer wins; later
// records for the same digest are ignored (all servers that produced the same
// content are interchangeable for reads). Safe to call on a nil receiver.
func (p *BlobProducers) record(d digest.Digest, server int) {
	if p == nil || d.IsZero() {
		return
	}
	p.m.LoadOrStore(d, server)
}

// lookup returns the recorded server for blob d, if any. Safe on a nil receiver.
func (p *BlobProducers) lookup(d digest.Digest) (int, bool) {
	if p == nil {
		return 0, false
	}
	v, ok := p.m.Load(d)
	if !ok {
		return 0, false
	}
	return v.(int), true
}

// recordResult notes that every output blob referenced by ar (output files,
// directory trees, stdout, stderr) lives on server idx. Safe on a nil receiver.
func (p *BlobProducers) recordResult(ar *rpb.ActionResult, idx int) {
	if p == nil || ar == nil {
		return
	}
	for _, f := range ar.GetOutputFiles() {
		p.record(digest.FromProto(f.GetDigest()), idx)
	}
	for _, d := range ar.GetOutputDirectories() {
		p.record(digest.FromProto(d.GetTreeDigest()), idx)
	}
	p.record(digest.FromProto(ar.GetStdoutDigest()), idx)
	p.record(digest.FromProto(ar.GetStderrDigest()), idx)
}
