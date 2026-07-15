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

// shardEntry is one parsed entry of a sharded flag value (-reapi_address or
// -reapi_instance). value is the address or instance name. weight is the
// relative share of actions routed to this shard (default 1). hasWeight records
// whether the entry carried an explicit "<weight>*" prefix, so formatShardList
// can round-trip the flag value.
type shardEntry struct {
	value     string
	weight    int
	hasWeight bool
}

// parseShardList parses a comma-separated flag value into shard entries.
// Whitespace around each entry is trimmed and empty entries are dropped.
//
// Each entry may carry an optional "<weight>*" prefix, where <weight> is a
// positive integer, e.g. "5*lx:50051". "*" never appears in an address or
// instance name, so the split is unambiguous and the weight stays up front.
// An entry with no "*" gets weight 1. A "*" whose left side is not a positive
// integer is an error, so a typo fails loudly instead of misrouting.
func parseShardList(s string) ([]shardEntry, error) {
	var entries []shardEntry
	for tok := range strings.SplitSeq(s, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		e := shardEntry{value: tok, weight: 1}
		if before, after, ok := strings.Cut(tok, "*"); ok {
			w, err := strconv.Atoi(before)
			if err != nil || w < 1 {
				return nil, fmt.Errorf("invalid shard weight %q in %q: weight must be a positive integer", before, tok)
			}
			if after == "" {
				return nil, fmt.Errorf("empty shard value after weight in %q", tok)
			}
			e.value = after
			e.weight = w
			e.hasWeight = true
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// formatShardList renders shard entries back into a comma-separated flag value,
// re-emitting the "<weight>*" prefix only for entries that carried one. Entries
// with an empty value are dropped.
func formatShardList(entries []shardEntry) string {
	var parts []string
	for _, e := range entries {
		if e.value == "" {
			continue
		}
		if e.hasWeight {
			parts = append(parts, fmt.Sprintf("%d*%s", e.weight, e.value))
		} else {
			parts = append(parts, e.value)
		}
	}
	return strings.Join(parts, ",")
}

// hash64 extracts a 64-bit routing value from an action digest. It uses the
// first 16 hex chars (64 bits) of the hash. A non-hex hash (should not happen
// for a real digest) falls back to a byte sum so routing stays deterministic.
// Both ShardIndex and WeightedShardIndex route through this so their fallback
// paths cannot diverge.
func hash64(d digest.Digest) uint64 {
	h := d.Hash
	if len(h) > 16 {
		h = h[:16]
	}
	v, err := strconv.ParseUint(h, 16, 64)
	if err != nil {
		var s uint64
		for i := range len(d.Hash) {
			s += uint64(d.Hash[i])
		}
		return s
	}
	return v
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
	return int(hash64(d) % uint64(n))
}

// WeightedShardIndex returns the client index in [0, len(weights)) that owns
// action digest d, giving each client a share of actions proportional to its
// weight. weights[i] is client i's weight.
//
// When weights is nil or every weight is equal, it falls back to ShardIndex, so
// the default (unweighted) case is byte-identical to today and existing action
// to shard mappings and cache locality are preserved.
func WeightedShardIndex(d digest.Digest, weights []int) int {
	n := len(weights)
	if n <= 1 {
		return 0
	}
	if allEqual(weights) {
		return ShardIndex(d, n)
	}
	var total uint64
	for _, w := range weights {
		if w < 1 {
			w = 1
		}
		total += uint64(w)
	}
	bucket := hash64(d) % total
	for i, w := range weights {
		if w < 1 {
			w = 1
		}
		if bucket < uint64(w) {
			return i
		}
		bucket -= uint64(w)
	}
	return n - 1
}

// allEqual reports whether every weight is the same (true for 0 or 1 element).
func allEqual(weights []int) bool {
	for _, w := range weights[1:] {
		if w != weights[0] {
			return false
		}
	}
	return true
}

// ShardIndexClients returns the client index that owns action digest d, using
// each client's weight. It is the routing entry point for holders that keep the
// client slice.
func ShardIndexClients(d digest.Digest, clients []*Client) int {
	n := len(clients)
	if n <= 1 {
		return 0
	}
	// Fast path: equal (default) weights route uniformly, matching the
	// unweighted ShardIndex and avoiding an allocation.
	equal := true
	for _, c := range clients[1:] {
		if c.weight != clients[0].weight {
			equal = false
			break
		}
	}
	if equal {
		return ShardIndex(d, n)
	}
	weights := make([]int, n)
	for i, c := range clients {
		weights[i] = c.weight
	}
	return WeightedShardIndex(d, weights)
}

// ClientWeights returns the per-client weights in the same order as clients, for
// holders that route by a derived slice rather than the clients themselves.
func ClientWeights(clients []*Client) []int {
	weights := make([]int, len(clients))
	for i, c := range clients {
		weights[i] = c.weight
	}
	return weights
}

// shardTarget is one backend a client is created for. Exactly one of address or
// instance varies across a sharded set; the other is shared.
type shardTarget struct {
	address  string
	instance string
	weight   int
}

// shardTargets derives the per-shard backends from opt. Sharding is over the
// -reapi_address list OR the -reapi_instance list, but not both at once. A
// "<weight>*" prefix is only allowed on the sharded (multi-entry) flag.
func shardTargets(opt Option) ([]shardTarget, error) {
	addrs, err := parseShardList(opt.Address)
	if err != nil {
		return nil, fmt.Errorf("invalid %s_address: %w", opt.Prefix, err)
	}
	if len(addrs) == 0 {
		return nil, errors.New("no reapi address")
	}
	insts, err := parseShardList(opt.Instance)
	if err != nil {
		return nil, fmt.Errorf("invalid %s_instance: %w", opt.Prefix, err)
	}
	if len(insts) == 0 {
		// Instance may be empty for non-RBE backends.
		insts = []shardEntry{{value: "", weight: 1}}
	}
	multiAddr := len(addrs) > 1
	multiInst := len(insts) > 1
	if multiAddr && multiInst {
		return nil, fmt.Errorf("cannot shard over both %s_address (%q) and %s_instance (%q) at once; put multiple entries in only one", opt.Prefix, opt.Address, opt.Prefix, opt.Instance)
	}
	// Sharding assumes each shard owns an isolated CAS reached over its own
	// execution address. A separate/shared CAS endpoint would send all CAS and
	// action-cache traffic to one server, so the other shards could not see
	// their inputs or results. Reject that combination instead of misrouting.
	if (multiAddr || multiInst) && opt.CASAddress != "" {
		return nil, fmt.Errorf("cannot combine a separate CAS address (%s_cas_address=%q) with sharded %s execution (address=%q instance=%q)", opt.Prefix, opt.CASAddress, opt.Prefix, opt.Address, opt.Instance)
	}
	switch {
	case multiInst:
		if addrs[0].hasWeight {
			return nil, fmt.Errorf("weight prefix on %s_address requires multiple addresses; sharding is over instances here", opt.Prefix)
		}
		targets := make([]shardTarget, 0, len(insts))
		for _, in := range insts {
			targets = append(targets, shardTarget{address: addrs[0].value, instance: in.value, weight: in.weight})
		}
		return targets, nil
	case multiAddr:
		if insts[0].hasWeight {
			return nil, fmt.Errorf("weight prefix on %s_instance requires multiple instances; sharding is over addresses here", opt.Prefix)
		}
		targets := make([]shardTarget, 0, len(addrs))
		for _, a := range addrs {
			targets = append(targets, shardTarget{address: a.value, instance: insts[0].value, weight: a.weight})
		}
		return targets, nil
	default:
		if addrs[0].hasWeight || insts[0].hasWeight {
			return nil, fmt.Errorf("weight prefix requires multiple %s_address or %s_instance entries", opt.Prefix, opt.Prefix)
		}
		return []shardTarget{{address: addrs[0].value, instance: insts[0].value, weight: 1}}, nil
	}
}

// NewSharded creates one Client per shard derived from opt. Sharding is over the
// -reapi_address list or the -reapi_instance list (see shardTargets). All
// clients share the same Option template (credentials, digest function, ...);
// only the sharded dimension (address or instance) and the weight differ. A
// single shard returns a one-element slice, identical to calling New directly.
//
// On error, any clients already created are closed.
func NewSharded(ctx context.Context, cred cred.Cred, opt Option) ([]*Client, error) {
	targets, err := shardTargets(opt)
	if err != nil {
		return nil, DialError{Err: err}
	}
	clients := make([]*Client, 0, len(targets))
	for _, t := range targets {
		o := opt
		o.Address = t.address
		o.Instance = t.instance
		c, err := New(ctx, cred, o)
		if err != nil {
			for _, c := range clients {
				c.Close()
			}
			return nil, err
		}
		c.weight = t.weight
		clients = append(clients, c)
	}
	return clients, nil
}
