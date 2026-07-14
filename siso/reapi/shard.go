// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/siso/auth/cred"
)

// SplitAddresses splits a comma-separated address list into its parts.
// Whitespace around each entry is trimmed and empty entries are dropped.
// A single address (the common case) returns a one-element slice.
func SplitAddresses(address string) []string {
	var addrs []string
	for a := range strings.SplitSeq(address, ",") {
		a = strings.TrimSpace(a)
		if a != "" {
			addrs = append(addrs, a)
		}
	}
	return addrs
}

// ShardIndex returns the client index in [0, n) that owns action digest d.
//
// The action digest is a content hash of the Action proto, identical on every
// server, so a given action always maps to the same backend. This maximizes
// cache hits and gives a roughly even split. n must be >= 1.
func ShardIndex(d digest.Digest, n int) int {
	if n <= 1 {
		return 0
	}
	// Use the first 16 hex chars (64 bits) of the hash as an integer.
	h := d.Hash
	if len(h) > 16 {
		h = h[:16]
	}
	v, err := strconv.ParseUint(h, 16, 64)
	if err != nil {
		// Non-hex hash (should not happen for a real digest). Fall back to
		// a byte sum so routing stays deterministic.
		var s uint64
		for i := range len(d.Hash) {
			s += uint64(d.Hash[i])
		}
		v = s
	}
	return int(v % uint64(n))
}

// NewSharded creates one Client per address in opt.Address (comma-separated).
// All clients share the same Option template (instance, credentials, digest
// function, ...); only the address differs. A single address returns a
// one-element slice, identical to calling New directly.
//
// On error, any clients already created are closed.
func NewSharded(ctx context.Context, cred cred.Cred, opt Option) ([]*Client, error) {
	addrs := SplitAddresses(opt.Address)
	if len(addrs) == 0 {
		return nil, DialError{Err: errors.New("no reapi address")}
	}
	// Sharding assumes each server owns an isolated CAS reached over its own
	// execution address. A shared/separate CAS endpoint would send all CAS and
	// action-cache traffic to one server, so the other execution shards could
	// not see their inputs or results. Reject that combination instead of
	// silently misrouting; per-shard CAS addresses are not supported.
	if len(addrs) > 1 && opt.CASAddress != "" {
		return nil, DialError{Err: fmt.Errorf("cannot combine a separate CAS address (%s_cas_address=%q) with multiple sharded execution addresses (%q)", opt.Prefix, opt.CASAddress, opt.Address)}
	}
	clients := make([]*Client, 0, len(addrs))
	for _, addr := range addrs {
		o := opt
		o.Address = addr
		c, err := New(ctx, cred, o)
		if err != nil {
			for _, c := range clients {
				c.Close()
			}
			return nil, err
		}
		clients = append(clients, c)
	}
	return clients, nil
}
