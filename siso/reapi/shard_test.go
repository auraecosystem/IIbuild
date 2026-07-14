// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/siso/auth/cred"
)

func TestSplitAddresses(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"lx:50051", []string{"lx:50051"}},
		{"lx:50051,lx2:50051", []string{"lx:50051", "lx2:50051"}},
		{" lx:50051 , lx2:50051 ", []string{"lx:50051", "lx2:50051"}},
		{"lx:50051,,lx2:50051", []string{"lx:50051", "lx2:50051"}},
		{"", nil},
		{" , ", nil},
	} {
		got := SplitAddresses(tc.in)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("SplitAddresses(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestNewShardedRejectsSeparateCASWithMultipleAddrs(t *testing.T) {
	ctx := t.Context()
	// A separate CAS address plus multiple sharded execution addresses is an
	// unsupported topology. The guard rejects it before any dial, so this does
	// not depend on a reachable server.
	opt := Option{Prefix: "reapi", Address: "lx:50051,lx2:50051", CASAddress: "cas:50051"}
	_, err := NewSharded(ctx, cred.Cred{}, opt)
	if err == nil {
		t.Fatal("NewSharded with separate CAS + multiple addrs = nil error, want error")
	}
	if !strings.Contains(err.Error(), "cannot combine a separate CAS address") {
		t.Errorf("NewSharded error = %v, want the CAS-combination guard message", err)
	}
}

func TestShardIndexDeterministic(t *testing.T) {
	d := digest.Digest{Hash: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef", SizeBytes: 42}
	for n := 1; n <= 8; n++ {
		first := ShardIndex(d, n)
		for range 100 {
			if got := ShardIndex(d, n); got != first {
				t.Fatalf("ShardIndex not deterministic for n=%d: %d != %d", n, got, first)
			}
		}
		if first < 0 || first >= n {
			t.Errorf("ShardIndex(_, %d) = %d, out of range", n, first)
		}
	}
}

func TestShardIndexSingleServer(t *testing.T) {
	// With n<=1 everything routes to index 0 (backward compatible).
	for _, h := range []string{"", "abc", "deadbeef", "0000"} {
		d := digest.Digest{Hash: h}
		if got := ShardIndex(d, 1); got != 0 {
			t.Errorf("ShardIndex(%q, 1) = %d, want 0", h, got)
		}
		if got := ShardIndex(d, 0); got != 0 {
			t.Errorf("ShardIndex(%q, 0) = %d, want 0", h, got)
		}
	}
}

func TestShardIndexEvenSplit(t *testing.T) {
	const (
		n       = 3
		samples = 30000
	)
	counts := make([]int, n)
	for i := range samples {
		sum := sha256.Sum256(fmt.Appendf(nil, "action-%d", i))
		d := digest.Digest{Hash: hex.EncodeToString(sum[:]), SizeBytes: int64(i)}
		idx := ShardIndex(d, n)
		if idx < 0 || idx >= n {
			t.Fatalf("ShardIndex out of range: %d", idx)
		}
		counts[idx]++
	}
	// Each bucket should get roughly samples/n. Allow +-10%.
	want := samples / n
	tol := want / 10
	for i, c := range counts {
		if c < want-tol || c > want+tol {
			t.Errorf("bucket %d got %d, want ~%d (+-%d); counts=%v", i, c, want, tol, counts)
		}
	}
}

func TestShardIndexNonHexFallback(t *testing.T) {
	// A non-hex hash still routes deterministically and in range.
	d := digest.Digest{Hash: "not-a-hex-hash-zzzz"}
	idx := ShardIndex(d, 4)
	if idx < 0 || idx >= 4 {
		t.Fatalf("ShardIndex(non-hex, 4) = %d, out of range", idx)
	}
	if got := ShardIndex(d, 4); got != idx {
		t.Errorf("non-hex ShardIndex not deterministic: %d != %d", got, idx)
	}
}
