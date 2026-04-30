// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package blobstore

import (
	"context"
	"testing"
	"time"

	"go.chromium.org/build/kajiya/digest"
)

func newTestPresence(t *testing.T) *VirtualPresence {
	t.Helper()
	return NewVirtualPresence(t.Context())
}

func TestVirtualPresence_EmptyBlobAlwaysPresent(t *testing.T) {
	v := newTestPresence(t)
	if got, want := v.Has("inv-1", digest.Empty), true; got != want {
		t.Errorf("Has(empty) = %v, want %v", got, want)
	}
	// And on a brand-new invocation:
	if got, want := v.Has("never-seen", digest.Empty), true; got != want {
		t.Errorf("Has(empty) on fresh invocation = %v, want %v", got, want)
	}
}

func TestVirtualPresence_PerInvocationIsolation(t *testing.T) {
	v := newTestPresence(t)
	d := digest.FromBlob([]byte("hello"))
	v.MarkPresent("inv-A", d)

	if got, want := v.Has("inv-A", d), true; got != want {
		t.Errorf("Has(inv-A, d) = %v, want %v", got, want)
	}
	if got, want := v.Has("inv-B", d), false; got != want {
		t.Errorf("Has(inv-B, d) = %v, want %v (per-invocation isolation broken)", got, want)
	}
}

func TestVirtualPresence_MarkAndHas(t *testing.T) {
	v := newTestPresence(t)
	d1 := digest.FromBlob([]byte("one"))
	d2 := digest.FromBlob([]byte("two"))
	d3 := digest.FromBlob([]byte("three"))

	v.MarkPresent("inv", d1, d2)
	if got, want := v.Has("inv", d1), true; got != want {
		t.Errorf("Has(d1) = %v, want %v", got, want)
	}
	if got, want := v.Has("inv", d2), true; got != want {
		t.Errorf("Has(d2) = %v, want %v", got, want)
	}
	if got, want := v.Has("inv", d3), false; got != want {
		t.Errorf("Has(d3) = %v, want %v (never marked)", got, want)
	}
}

func TestVirtualPresence_SweepEvictsIdle(t *testing.T) {
	v := NewVirtualPresence(context.Background())

	// Drive time manually so we can control when entries become idle.
	current := time.Unix(0, 0)
	v.now = func() time.Time { return current }
	v.ttl = 10 * time.Minute

	d := digest.FromBlob([]byte("x"))
	v.MarkPresent("idle", d)
	current = current.Add(5 * time.Minute)
	v.MarkPresent("recent", d)

	// 6 minutes after the second mark: idle's lastSeen is 11 min ago (evict),
	// recent's is 6 min ago (keep).
	current = current.Add(6 * time.Minute)
	v.sweep()

	if got, want := v.Has("idle", d), false; got != want {
		t.Errorf("Has(idle, d) after sweep = %v, want %v (expected eviction)", got, want)
	}
	if got, want := v.Has("recent", d), true; got != want {
		t.Errorf("Has(recent, d) after sweep = %v, want %v (should still be present)", got, want)
	}
}
