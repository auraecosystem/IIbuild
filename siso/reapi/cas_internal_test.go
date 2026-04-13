// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"testing"

	"go.chromium.org/build/siso/reapi/digest"
)

func TestCreateBatchReadBlobsRequests(t *testing.T) {
	tests := []struct {
		name          string
		digests       []digest.Digest
		responseLimit int64
		wantBatches   int
	}{
		{
			name:          "empty",
			digests:       nil,
			responseLimit: 1000,
			wantBatches:   0,
		},
		{
			name: "single blob",
			digests: []digest.Digest{
				{Hash: "a", SizeBytes: 100},
			},
			responseLimit: 1000,
			wantBatches:   1,
		},
		{
			name: "all fit in one batch",
			digests: []digest.Digest{
				{Hash: "a", SizeBytes: 100},
				{Hash: "b", SizeBytes: 200},
				{Hash: "c", SizeBytes: 300},
			},
			responseLimit: 1000,
			wantBatches:   1,
		},
		{
			name: "split into two batches by size",
			digests: []digest.Digest{
				{Hash: "a", SizeBytes: 600},
				{Hash: "b", SizeBytes: 600},
			},
			responseLimit: 1000,
			wantBatches:   2,
		},
		{
			name: "split by blob count limit",
			digests: func() []digest.Digest {
				var ds []digest.Digest
				for i := range 2500 {
					ds = append(ds, digest.Digest{Hash: string(rune(i)), SizeBytes: 10})
				}
				return ds
			}(),
			responseLimit: 10 * 1024 * 1024,
			wantBatches:   3, // 1000 + 1000 + 500
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			batches := createBatchReadBlobsRequests("test-instance", tt.digests, tt.responseLimit)
			if len(batches) != tt.wantBatches {
				t.Errorf("got %d batches, want %d", len(batches), tt.wantBatches)
				for i, b := range batches {
					t.Logf("  batch %d: %d digests", i, len(b.Digests))
				}
			}
			// Verify all digests are accounted for.
			total := 0
			for _, b := range batches {
				total += len(b.Digests)
				if b.InstanceName != "test-instance" {
					t.Errorf("batch InstanceName = %q, want %q", b.InstanceName, "test-instance")
				}
			}
			if total != len(tt.digests) {
				t.Errorf("total digests across batches = %d, want %d", total, len(tt.digests))
			}
		})
	}
}
