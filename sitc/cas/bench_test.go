// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// BenchmarkFetchSerial is the baseline for the CAS batching work: fetch N
// distinct blobs one at a time into a cold local store. It measures the
// store plumbing (fetch, verify, adopt, shard layout); the network round
// trips that dominate real cold builds come on top of this and are measured
// by the T2 scenarios. Per house rule, this baseline exists before any
// batching change lands.
func BenchmarkFetchSerial(b *testing.B) {
	const (
		numBlobs = 256
		blobSize = 4096
	)
	mockDir := b.TempDir()
	type blob struct {
		hash string
		size int64
	}
	blobs := make([]blob, numBlobs)
	for i := range blobs {
		content := make([]byte, blobSize)
		copy(content, fmt.Sprintf("blob-%d-", i))
		sum := sha256.Sum256(content)
		hash := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(mockDir, hash), content, 0644); err != nil {
			b.Fatalf("WriteFile: %v", err)
		}
		blobs[i] = blob{hash: hash, size: int64(blobSize)}
	}

	ctx := b.Context()
	storeParent := b.TempDir()
	var storeSeq int
	for b.Loop() {
		b.StopTimer()
		storeSeq++
		root := filepath.Join(storeParent, fmt.Sprintf("cas%06d", storeSeq))
		if err := os.MkdirAll(root, 0755); err != nil {
			b.Fatalf("MkdirAll: %v", err)
		}
		store := NewStore(root, mockDir, nil, nil)
		b.StartTimer()

		for _, bl := range blobs {
			if _, err := store.FilePath(ctx, bl.hash, bl.size); err != nil {
				b.Fatalf("FilePath %s: %v", bl.hash, err)
			}
		}

		b.StopTimer()
		if err := os.RemoveAll(root); err != nil {
			b.Fatalf("RemoveAll: %v", err)
		}
		b.StartTimer()
	}
	b.ReportMetric(numBlobs, "blobs/op")
}

// BenchmarkDiskHitParallel measures expired tracker entries that must be
// revalidated against an already populated on-disk cache.
func BenchmarkDiskHitParallel(b *testing.B) {
	const numBlobs = 1024
	store := NewStore(b.TempDir(), "", nil, nil)
	type blob struct {
		hash string
		size int64
	}
	blobs := make([]blob, numBlobs)
	for i := range blobs {
		content := fmt.Appendf(nil, "disk-hit-%d", i)
		hash := hashOf(content)
		path, err := store.PathFor(hash)
		if err != nil {
			b.Fatalf("PathFor: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			b.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(path, content, 0644); err != nil {
			b.Fatalf("WriteFile: %v", err)
		}
		blobs[i] = blob{hash: hash, size: int64(len(content))}
	}
	store.trackerRefresh = 0
	b.ReportAllocs()
	b.ResetTimer()

	var next atomic.Uint64
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			bl := blobs[next.Add(1)%numBlobs]
			if _, err := store.FilePath(b.Context(), bl.hash, bl.size); err != nil {
				b.Errorf("FilePath: %v", err)
				return
			}
		}
	})
}
