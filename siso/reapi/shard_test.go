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

func TestParseShardList(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []shardEntry
	}{
		{"lx:50051", []shardEntry{{value: "lx:50051", weight: 1}}},
		{"lx:50051,lx2:50051", []shardEntry{{value: "lx:50051", weight: 1}, {value: "lx2:50051", weight: 1}}},
		{" lx:50051 , lx2:50051 ", []shardEntry{{value: "lx:50051", weight: 1}, {value: "lx2:50051", weight: 1}}},
		{"lx:50051,,lx2:50051", []shardEntry{{value: "lx:50051", weight: 1}, {value: "lx2:50051", weight: 1}}},
		{"", nil},
		{" , ", nil},
		// weight prefix
		{"5*lx:50051", []shardEntry{{value: "lx:50051", weight: 5, hasWeight: true}}},
		{"5*lx:50051,2*lx2:50051", []shardEntry{{value: "lx:50051", weight: 5, hasWeight: true}, {value: "lx2:50051", weight: 2, hasWeight: true}}},
		{"5*projects/p/instances/i", []shardEntry{{value: "projects/p/instances/i", weight: 5, hasWeight: true}}},
		// mixed weighted / unweighted
		{"5*lx:50051,lx2:50051", []shardEntry{{value: "lx:50051", weight: 5, hasWeight: true}, {value: "lx2:50051", weight: 1}}},
	} {
		got, err := parseShardList(tc.in)
		if err != nil {
			t.Errorf("parseShardList(%q) error: %v", tc.in, err)
			continue
		}
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("parseShardList(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestParseShardListErrors(t *testing.T) {
	for _, in := range []string{
		"0*lx:50051",   // weight must be positive
		"-1*lx:50051",  // negative left side
		"abc*lx:50051", // non-integer weight
		"5*",           // empty value after weight
	} {
		if _, err := parseShardList(in); err == nil {
			t.Errorf("parseShardList(%q) = nil error, want error", in)
		}
	}
}

func TestFormatShardListRoundTrip(t *testing.T) {
	for _, in := range []string{
		"projects/p/instances/i",
		"lx:50051,lx2:50051",
		"5*lx:50051,2*lx2:50051",
		"5*projects/a/instances/i,2*projects/b/instances/i",
	} {
		entries, err := parseShardList(in)
		if err != nil {
			t.Fatalf("parseShardList(%q): %v", in, err)
		}
		if got := formatShardList(entries); got != in {
			t.Errorf("formatShardList(parseShardList(%q)) = %q, want %q", in, got, in)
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

func TestNewShardedRejectsSeparateCASWithMultipleInstances(t *testing.T) {
	ctx := t.Context()
	opt := Option{Prefix: "reapi", Address: "rbe:443", Instance: "projects/a/instances/i,projects/b/instances/i", CASAddress: "cas:50051"}
	_, err := NewSharded(ctx, cred.Cred{}, opt)
	if err == nil {
		t.Fatal("NewSharded with separate CAS + multiple instances = nil error, want error")
	}
	if !strings.Contains(err.Error(), "cannot combine a separate CAS address") {
		t.Errorf("NewSharded error = %v, want the CAS-combination guard message", err)
	}
}

// TestShardTargets exercises the topology validation and target derivation
// without dialing (shardTargets does no I/O).
func TestShardTargets(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opt     Option
		want    []shardTarget
		wantErr string
	}{
		{
			name: "single",
			opt:  Option{Prefix: "reapi", Address: "rbe:443", Instance: "projects/p/instances/i"},
			want: []shardTarget{{address: "rbe:443", instance: "projects/p/instances/i", weight: 1}},
		},
		{
			name: "shard by address",
			opt:  Option{Prefix: "reapi", Address: "5*lx:50051,2*lx2:50051", Instance: "default_instance"},
			want: []shardTarget{
				{address: "lx:50051", instance: "default_instance", weight: 5},
				{address: "lx2:50051", instance: "default_instance", weight: 2},
			},
		},
		{
			name: "shard by instance",
			opt:  Option{Prefix: "reapi", Address: "rbe:443", Instance: "5*projects/a/instances/i,2*projects/b/instances/i"},
			want: []shardTarget{
				{address: "rbe:443", instance: "projects/a/instances/i", weight: 5},
				{address: "rbe:443", instance: "projects/b/instances/i", weight: 2},
			},
		},
		{
			name:    "both multi",
			opt:     Option{Prefix: "reapi", Address: "lx:50051,lx2:50051", Instance: "i1,i2"},
			wantErr: "cannot shard over both",
		},
		{
			name:    "weight on single instance",
			opt:     Option{Prefix: "reapi", Address: "lx:50051,lx2:50051", Instance: "5*default_instance"},
			wantErr: "weight prefix on reapi_instance requires multiple instances",
		},
		{
			name:    "weight on single address",
			opt:     Option{Prefix: "reapi", Address: "5*rbe:443", Instance: "i1,i2"},
			wantErr: "weight prefix on reapi_address requires multiple addresses",
		},
		{
			name:    "weight on lone shard",
			opt:     Option{Prefix: "reapi", Address: "rbe:443", Instance: "5*projects/p/instances/i"},
			wantErr: "weight prefix requires multiple",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := shardTargets(tc.opt)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("shardTargets() error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("shardTargets() error: %v", err)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("shardTargets() = %v, want %v", got, tc.want)
			}
		})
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

func TestWeightedShardIndexEqualsShardIndex(t *testing.T) {
	// With nil or all-equal weights, weighted routing must be byte-identical to
	// the unweighted ShardIndex, so existing action->shard mappings and cache
	// locality are preserved.
	digests := []digest.Digest{
		{Hash: "not-a-hex-hash-zzzz"}, // non-hex fallback path
	}
	for i := range 2000 {
		sum := sha256.Sum256(fmt.Appendf(nil, "action-%d", i))
		digests = append(digests, digest.Digest{Hash: hex.EncodeToString(sum[:]), SizeBytes: int64(i)})
	}
	for _, weights := range [][]int{nil, {1}, {1, 1, 1}, {3, 3, 3}, {7, 7}} {
		n := len(weights)
		for _, d := range digests {
			if got, want := WeightedShardIndex(d, weights), ShardIndex(d, n); got != want {
				t.Fatalf("WeightedShardIndex(%v, %v) = %d, want ShardIndex = %d", d.Hash, weights, got, want)
			}
		}
	}
}

func TestUpdateProjectID(t *testing.T) {
	const rbe = "remotebuildexecution.googleapis.com:443"
	for _, tc := range []struct {
		name         string
		address      string
		instance     string
		projID       string
		wantInstance string
		wantProjID   string
	}{
		{
			name:         "bare instance with project",
			address:      rbe,
			instance:     "default_instance",
			projID:       "myproj",
			wantInstance: "projects/myproj/instances/default_instance",
			wantProjID:   "myproj",
		},
		{
			name:         "qualified instance infers project",
			address:      rbe,
			instance:     "projects/foo/instances/default_instance",
			projID:       "",
			wantInstance: "projects/foo/instances/default_instance",
			wantProjID:   "foo",
		},
		{
			name:         "bare instance without project is invalidated",
			address:      rbe,
			instance:     "default_instance",
			projID:       "",
			wantInstance: "",
			wantProjID:   "",
		},
		{
			name:         "multi instance cross project keeps each project",
			address:      rbe,
			instance:     "projects/a/instances/i,projects/b/instances/i",
			projID:       "",
			wantInstance: "projects/a/instances/i,projects/b/instances/i",
			wantProjID:   "a",
		},
		{
			name:         "multi instance weighted preserves weights",
			address:      rbe,
			instance:     "5*projects/a/instances/i,2*projects/b/instances/i",
			projID:       "",
			wantInstance: "5*projects/a/instances/i,2*projects/b/instances/i",
			wantProjID:   "a",
		},
		{
			name:         "non-rbe address unchanged",
			address:      "lx:50051",
			instance:     "default_instance",
			projID:       "myproj",
			wantInstance: "default_instance",
			wantProjID:   "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := Option{Address: tc.address, Instance: tc.instance}
			gotProjID := o.UpdateProjectID(tc.projID)
			if gotProjID != tc.wantProjID {
				t.Errorf("UpdateProjectID projID = %q, want %q", gotProjID, tc.wantProjID)
			}
			if o.Instance != tc.wantInstance {
				t.Errorf("UpdateProjectID instance = %q, want %q", o.Instance, tc.wantInstance)
			}
		})
	}
}

func TestWeightedShardIndexDistribution(t *testing.T) {
	weights := []int{5, 2}
	const samples = 70000
	counts := make([]int, len(weights))
	for i := range samples {
		sum := sha256.Sum256(fmt.Appendf(nil, "action-%d", i))
		d := digest.Digest{Hash: hex.EncodeToString(sum[:]), SizeBytes: int64(i)}
		idx := WeightedShardIndex(d, weights)
		if idx < 0 || idx >= len(weights) {
			t.Fatalf("WeightedShardIndex out of range: %d", idx)
		}
		counts[idx]++
	}
	total := weights[0] + weights[1]
	for i, w := range weights {
		want := samples * w / total
		tol := want / 10 // +-10%
		if counts[i] < want-tol || counts[i] > want+tol {
			t.Errorf("bucket %d got %d, want ~%d (+-%d); counts=%v", i, counts[i], want, tol, counts)
		}
	}
}
