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
	"go.chromium.org/build/siso/path"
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

func (f *fakeBatchFetcher) GetMulti(ctx context.Context, digests []digest.Digest) (map[digest.Digest][]byte, func(), error) {
	f.calls.Add(1)
	f.digests.Add(int64(len(digests)))
	result := make(map[digest.Digest][]byte)
	for _, d := range digests {
		if data, ok := f.blobs[d]; ok {
			result[d] = data
		}
	}
	return result, func() {}, nil
}

// flushTestHelper creates a HashFS in a temp dir and returns it with cleanup.
func flushTestHelper(t *testing.T, fetcher hashfs.BatchFetcher) (*hashfs.HashFS, string) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	_ = os.MkdirAll(filepath.Join(dir, "gen"), 0755)
	hashFS, err := hashfs.New(ctx, hashfs.Option{BatchFetcher: fetcher})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hashFS.Close(ctx) })
	return hashFS, dir
}

func TestFlush_BatchFetch(t *testing.T) {
	ctx := t.Context()
	fetcher := newFakeBatchFetcher()
	hashFS, dir := flushTestHelper(t, fetcher)

	// Create entries with remote content (simulating RecordOutputs from a cache hit).
	now := time.Now()
	var names []path.Path
	for i := range 10 {
		name := fmt.Sprintf("gen/file_%d.h", i)
		content := fmt.Sprintf("// generated file %d\n", i)
		d := fetcher.put([]byte(content))
		err := hashFS.Update(ctx, dir, []hashfs.UpdateEntry{{
			Name:  path.Path(name),
			Entry: &merkletree.Entry{Name: path.Path(name), Data: digest.NewData(nil, d)},
			Mode:  0644, ModTime: now, CmdHash: []byte("test-cmd"), UpdatedTime: now, IsChanged: true,
		}})
		if err != nil {
			t.Fatalf("Update(%s): %v", name, err)
		}
		names = append(names, path.Path(name))
	}

	if err := hashFS.Flush(ctx, dir, names); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if fetcher.calls.Load() == 0 {
		t.Error("BatchFetcher.GetMulti was never called")
	}
	for i, name := range names {
		want := fmt.Sprintf("// generated file %d\n", i)
		got, err := os.ReadFile(filepath.Join(dir, string(name)))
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
	// Fetcher with no blobs (simulates total failure).
	fetcher := newFakeBatchFetcher()
	hashFS, dir := flushTestHelper(t, fetcher)

	content := []byte("fallback content")
	name := path.Path("gen/fallback.h")
	_ = hashFS.Update(ctx, dir, []hashfs.UpdateEntry{{
		Name:  name,
		Entry: &merkletree.Entry{Name: name, Data: digest.FromBytes(string(name), content)},
		Mode:  0644, ModTime: time.Now(), CmdHash: []byte("test"), UpdatedTime: time.Now(), IsChanged: true,
	}})

	if err := hashFS.Flush(ctx, dir, []path.Path{name}); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, string(name)))
	if string(got) != string(content) {
		t.Errorf("ReadFile = %q, want %q", got, content)
	}
}

func TestFlush_NoBatchFetcher(t *testing.T) {
	ctx := t.Context()
	hashFS, dir := flushTestHelper(t, nil)

	content := []byte("no batch fetcher")
	name := path.Path("gen/nobatch.h")
	_ = hashFS.Update(ctx, dir, []hashfs.UpdateEntry{{
		Name:  name,
		Entry: &merkletree.Entry{Name: name, Data: digest.FromBytes(string(name), content)},
		Mode:  0644, ModTime: time.Now(), CmdHash: []byte("test"), UpdatedTime: time.Now(), IsChanged: true,
	}})

	if err := hashFS.Flush(ctx, dir, []path.Path{name}); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, string(name)))
	if string(got) != string(content) {
		t.Errorf("ReadFile = %q, want %q", got, content)
	}
}

func TestFlush_BatchFetchPartialFailure(t *testing.T) {
	ctx := t.Context()
	fetcher := newFakeBatchFetcher()
	hashFS, dir := flushTestHelper(t, fetcher)
	now := time.Now()

	// File 1: content in batch fetcher (will be batch-fetched).
	batchContent := []byte("batch fetched content")
	batchDigest := fetcher.put(batchContent)
	// File 2: content NOT in batch fetcher, has FromBytes source (per-file fallback).
	fallbackContent := []byte("fallback per-file content")

	names := []path.Path{"gen/batched.h", "gen/fallback.h"}
	for _, e := range []hashfs.UpdateEntry{
		{
			Name:  names[0],
			Entry: &merkletree.Entry{Name: names[0], Data: digest.NewData(nil, batchDigest)},
			Mode:  0644, ModTime: now, CmdHash: []byte("test"), UpdatedTime: now, IsChanged: true,
		},
		{
			Name:  names[1],
			Entry: &merkletree.Entry{Name: names[1], Data: digest.FromBytes(string(names[1]), fallbackContent)},
			Mode:  0644, ModTime: now, CmdHash: []byte("test"), UpdatedTime: now, IsChanged: true,
		},
	} {
		if err := hashFS.Update(ctx, dir, []hashfs.UpdateEntry{e}); err != nil {
			t.Fatal(err)
		}
	}

	if err := hashFS.Flush(ctx, dir, names); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if got, _ := os.ReadFile(filepath.Join(dir, string(names[0]))); string(got) != string(batchContent) {
		t.Errorf("batched file: got %q, want %q", got, batchContent)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, string(names[1]))); string(got) != string(fallbackContent) {
		t.Errorf("fallback file: got %q, want %q", got, fallbackContent)
	}
}

func TestFlush_BatchFetchManyFiles(t *testing.T) {
	ctx := t.Context()
	fetcher := newFakeBatchFetcher()
	hashFS, dir := flushTestHelper(t, fetcher)
	now := time.Now()

	var names []path.Path
	contents := make(map[path.Path]string)
	for i := range 500 {
		name := path.Path(fmt.Sprintf("gen/file_%04d.h", i))
		content := fmt.Sprintf("// file %d padding %0200d\n", i, i)
		d := fetcher.put([]byte(content))
		_ = hashFS.Update(ctx, dir, []hashfs.UpdateEntry{{
			Name:  name,
			Entry: &merkletree.Entry{Name: name, Data: digest.NewData(nil, d)},
			Mode:  0644, ModTime: now, CmdHash: []byte("test"), UpdatedTime: now, IsChanged: true,
		}})
		names = append(names, name)
		contents[name] = content
	}

	if err := hashFS.Flush(ctx, dir, names); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if fetcher.calls.Load() == 0 {
		t.Error("BatchFetcher.GetMulti was never called")
	}
	for _, name := range names {
		got, err := os.ReadFile(filepath.Join(dir, string(name)))
		if err != nil {
			t.Errorf("ReadFile(%s): %v", name, err)
			continue
		}
		if string(got) != contents[name] {
			t.Errorf("ReadFile(%s) content mismatch", name)
		}
	}
}

func TestFlush_BatchFetchSharedDigest(t *testing.T) {
	ctx := t.Context()
	fetcher := newFakeBatchFetcher()
	hashFS, dir := flushTestHelper(t, fetcher)
	now := time.Now()

	// Two files with the same content (same digest).
	content := []byte("shared content between files")
	d := fetcher.put(content)

	names := []path.Path{"gen/copy_a.h", "gen/copy_b.h"}
	for _, name := range names {
		_ = hashFS.Update(ctx, dir, []hashfs.UpdateEntry{{
			Name:  name,
			Entry: &merkletree.Entry{Name: name, Data: digest.NewData(nil, d)},
			Mode:  0644, ModTime: now, CmdHash: []byte("test"), UpdatedTime: now, IsChanged: true,
		}})
	}

	if err := hashFS.Flush(ctx, dir, names); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	for _, name := range names {
		got, err := os.ReadFile(filepath.Join(dir, string(name)))
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		if string(got) != string(content) {
			t.Errorf("ReadFile(%s) = %q, want %q", name, got, content)
		}
	}
}

// TestFlush_ConcurrentReverseOrderNoDeadlock guards against a lock-order
// cycle when two goroutines call Flush concurrently with input lists that
// share virtual entries in reversed order. Pre-fix, each goroutine
// consumed one shared entry's lready token then blocked on the other's,
// deadlocking permanently. Post-fix (sort+dedupe at Flush entry), both
// callers consume tokens in the same canonical order and can never cycle.
//
// Uses 200 shared entries so the Phase-1 loops overlap: with only 2
// entries the scheduler tends to complete one goroutine's Flush before
// the other starts, missing the interleaving window entirely.
func TestFlush_ConcurrentReverseOrderNoDeadlock(t *testing.T) {
	ctx := t.Context()
	fetcher := newFakeBatchFetcher()
	hashFS, dir := flushTestHelper(t, fetcher)

	now := time.Now()
	const n = 200
	names := make([]path.Path, n)
	for i := range n {
		name := path.Path(fmt.Sprintf("gen/shared_%03d.h", i))
		content := fmt.Appendf(nil, "content %d", i)
		d := fetcher.put(content)
		if err := hashFS.Update(ctx, dir, []hashfs.UpdateEntry{{
			Name:  name,
			Entry: &merkletree.Entry{Name: name, Data: digest.NewData(nil, d)},
			Mode:  0644, ModTime: now, CmdHash: []byte("test"), UpdatedTime: now, IsChanged: true,
		}}); err != nil {
			t.Fatal(err)
		}
		names[i] = name
	}

	reversed := make([]path.Path, n)
	for i, name := range names {
		reversed[n-1-i] = name
	}

	// Start-barrier so both goroutines enter Phase 1 in close proximity.
	start := make(chan struct{})
	errs := make(chan error, 2)
	go func() {
		<-start
		errs <- hashFS.Flush(ctx, dir, names)
	}()
	go func() {
		<-start
		errs <- hashFS.Flush(ctx, dir, reversed)
	}()
	close(start)

	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Errorf("Flush #%d: %v", i, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("Flush #%d: timed out; likely Phase 1 lock-order cycle on shared virtual entries", i)
		}
	}
}
