// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/reapi"
)

// TestReapiInstanceForActionShard checks that a `siso fetch` hint for an action
// owned by a non-primary shard names that shard's instance, not the primary's.
// With instance sharding the produced blobs live in the owning shard's instance
// CAS, so a hint with the primary instance would fail with NotFound.
func TestReapiInstanceForActionShard(t *testing.T) {
	ctx := t.Context()
	// Two isolated shards behind one address, distinct instances. nil conns are
	// fine: this test never issues an RPC.
	c0, err := reapi.NewFromConn(ctx, reapi.Option{Instance: "instA"}, cred.Cred{}, nil, nil)
	if err != nil {
		t.Fatalf("NewFromConn c0: %v", err)
	}
	c1, err := reapi.NewFromConn(ctx, reapi.Option{Instance: "instB"}, cred.Cred{}, nil, nil)
	if err != nil {
		t.Fatalf("NewFromConn c1: %v", err)
	}
	clients := []*reapi.Client{c0, c1}
	b := &Builder{reapiclient: c0, reapiclients: clients}

	// Find an action digest that routes to the non-primary shard (index 1).
	var d1 digest.Digest
	for i := 0; ; i++ {
		sum := sha256.Sum256(fmt.Appendf(nil, "aux-%d", i))
		cand := digest.Digest{Hash: hex.EncodeToString(sum[:]), SizeBytes: int64(i)}
		if reapi.ShardIndexClients(cand, clients) == 1 {
			d1 = cand
			break
		}
	}

	cmd := &execute.Cmd{}
	cmd.SetActionDigest(d1)
	if got, want := b.reapiInstanceForAction(cmd), "instB"; got != want {
		t.Errorf("reapiInstanceForAction(shard-1 action) = %q, want %q", got, want)
	}
	hint := formatAuxiliaryOutput("gen/foo.h", d1, b.reapiInstanceForAction(cmd), digest.SHA256)
	if !strings.Contains(hint, "-reapi_instance instB") {
		t.Errorf("fetch hint = %q, want it to name instance instB", hint)
	}

	// No remote action digest (local run / fallback) falls back to the primary.
	local := &execute.Cmd{}
	if got, want := b.reapiInstanceForAction(local), "instA"; got != want {
		t.Errorf("reapiInstanceForAction(no action digest) = %q, want primary %q", got, want)
	}
}
