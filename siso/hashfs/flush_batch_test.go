// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// fakeBatchFetcher implements hashfs.BatchFetcher for testing.
type fakeBatchFetcher struct {
	blobs   map[digest.Digest][]byte
	calls   atomic.Int64
	digests atomic.Int64
}

func newFakeBatchFetcher() *fakeBatchFetcher {
	return &fakeBatchFetcher{
		blobs: make(map[digest.Digest][]byte),
	}
}

func (f *fakeBatchFetcher) put(content []byte) digest.Digest {
	d := digest.FromBytes("test", content)
	f.blobs[d.Digest()] = content
	return d.Digest()
}

func (f *fakeBatchFetcher) GetMulti(ctx context.Context, digests []digest.Digest) (map[digest.Digest][]byte, error) {
	f.calls.Add(1)
	f.digests.Add(int64(len(digests)))
	result := make(map[digest.Digest][]byte)
	for _, d := range digests {
		if data, ok := f.blobs[d]; ok {
			result[d] = data
		}
	}
	return result, nil
}

func TestFlush_BatchFetch(t *testing.T) {
	ctx := t.Context()
	fetcher := newFakeBatchFetcher()

	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	err := os.MkdirAll(filepath.Join(dir, "gen"), 0755)
	if err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{
		BatchFetcher: fetcher,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hashFS.Close(ctx) })

	// Create entries with remote content (simulating RecordOutputs from a cache hit).
	now := time.Now()
	var names []string
	for i := range 10 {
		name := fmt.Sprintf("gen/file_%d.h", i)
		content := fmt.Sprintf("// generated file %d\n", i)
		d := fetcher.put([]byte(content))
		err := hashFS.Update(ctx, dir, []hashfs.UpdateEntry{
			{
				Name: name,
				Entry: &merkletree.Entry{
					Name: name,
					Data: digest.NewData(nil, d),
				},
				Mode:        0644,
				ModTime:     now,
				CmdHash:     []byte("test-cmd"),
				UpdatedTime: now,
				IsChanged:   true,
			},
		})
		if err != nil {
			t.Fatalf("Update(%s): %v", name, err)
		}
		names = append(names, name)
	}

	// Flush should use the batch fetcher.
	err = hashFS.Flush(ctx, dir, names)
	if err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// Verify batch fetcher was called.
	if fetcher.calls.Load() == 0 {
		t.Error("BatchFetcher.GetMulti was never called")
	}

	// Verify files are on disk with correct content.
	for i, name := range names {
		want := fmt.Sprintf("// generated file %d\n", i)
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("ReadFile(%s): %v", name, err)
			continue
		}
		if string(got) != want {
			t.Errorf("ReadFile(%s) = %q, want %q", name, got, want)
		}
	}
}

func TestFlush_BatchFetchFallback(t *testing.T) {
	ctx := t.Context()

	// Fetcher that always returns empty (simulates total failure).
	fetcher := &fakeBatchFetcher{
		blobs: make(map[digest.Digest][]byte),
	}

	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	err := os.MkdirAll(filepath.Join(dir, "gen"), 0755)
	if err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{
		BatchFetcher: fetcher,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hashFS.Close(ctx) })

	// Create an entry. The batch fetcher won't have the content,
	// so Flush should fall back to the entry's source.
	content := []byte("fallback content")
	name := "gen/fallback.h"
	err = hashFS.Update(ctx, dir, []hashfs.UpdateEntry{
		{
			Name: name,
			Entry: &merkletree.Entry{
				Name: name,
				Data: digest.FromBytes(name, content),
			},
			Mode:        0644,
			ModTime:     time.Now(),
			CmdHash:     []byte("test"),
			UpdatedTime: time.Now(),
			IsChanged:   true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Flush: batch fetch returns nothing, but the entry has a BytesSource
	// so the per-file fallback should work.
	err = hashFS.Flush(ctx, dir, []string{name})
	if err != nil {
		t.Fatalf("Flush: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(content) {
		t.Errorf("ReadFile = %q, want %q", got, content)
	}
}

func TestFlush_NoBatchFetcher(t *testing.T) {
	ctx := t.Context()

	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	err := os.MkdirAll(filepath.Join(dir, "gen"), 0755)
	if err != nil {
		t.Fatal(err)
	}

	// No BatchFetcher set. Flush should work via per-file source.
	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hashFS.Close(ctx) })

	content := []byte("no batch fetcher")
	name := "gen/nobatch.h"
	err = hashFS.Update(ctx, dir, []hashfs.UpdateEntry{
		{
			Name: name,
			Entry: &merkletree.Entry{
				Name: name,
				Data: digest.FromBytes(name, content),
			},
			Mode:        0644,
			ModTime:     time.Now(),
			CmdHash:     []byte("test"),
			UpdatedTime: time.Now(),
			IsChanged:   true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	err = hashFS.Flush(ctx, dir, []string{name})
	if err != nil {
		t.Fatalf("Flush: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(content) {
		t.Errorf("ReadFile = %q, want %q", got, content)
	}
}
