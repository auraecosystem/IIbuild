// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package metrics

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRecord(t *testing.T) {
	m := New()
	m.Record("read", 500*time.Microsecond, 100)
	m.Record("read", 5*time.Millisecond, 200)
	m.Record("read", 500*time.Millisecond, 0)
	m.Record("unknown_op", time.Second, 1) // silently ignored

	if got, want := m.Read.Count, uint64(3); got != want {
		t.Errorf("Read.Count = %d, want %d", got, want)
	}
	if got, want := m.Read.TotalBytes, uint64(300); got != want {
		t.Errorf("Read.TotalBytes = %d, want %d", got, want)
	}
	if got, want := m.Read.MaxTimeNs, uint64(500*time.Millisecond); got != want {
		t.Errorf("Read.MaxTimeNs = %d, want %d", got, want)
	}
	if got, want := m.Read.BucketUnder1ms, uint64(1); got != want {
		t.Errorf("Read.BucketUnder1ms = %d, want %d", got, want)
	}
	if got, want := m.Read.BucketUnder10ms, uint64(1); got != want {
		t.Errorf("Read.BucketUnder10ms = %d, want %d", got, want)
	}
	if got, want := m.Read.BucketOver100ms, uint64(1); got != want {
		t.Errorf("Read.BucketOver100ms = %d, want %d", got, want)
	}
}

func TestJSON(t *testing.T) {
	m := New()
	m.Record("lookup", time.Millisecond, 0)
	b, err := m.JSON()
	if err != nil {
		t.Fatalf("JSON() failed: %v", err)
	}
	var got Metrics
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}
	if got.Lookup.Count != 1 {
		t.Errorf("Lookup.Count = %d, want 1", got.Lookup.Count)
	}
	if got.Lookup.TotalBytes != 0 {
		t.Errorf("Lookup.TotalBytes = %d, want 0", got.Lookup.TotalBytes)
	}
}
