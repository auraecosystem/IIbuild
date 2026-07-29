// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/hashigo/digest"
)

// putLocalBlob writes a blob file with the given content and mtime straight
// into the store's on-disk layout, like a fetch from an earlier session.
func putLocalBlob(t *testing.T, s *Store, content string, mtime time.Time) digest.Digest {
	t.Helper()
	d := digest.SHA256.FromBytes([]byte(content))
	p, err := s.PathFor(d.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestGCDeletesOldestFirst(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	now := time.Now()

	var old, young []digest.Digest
	var totalBytes int64
	for i := range 10 {
		content := fmt.Sprintf("old blob %d with some padding content", i)
		old = append(old, putLocalBlob(t, s, content, now.Add(-time.Duration(48-i)*time.Hour)))
		totalBytes += int64(len(content))
	}
	for i := range 5 {
		content := fmt.Sprintf("young blob %d with some padding content", i)
		young = append(young, putLocalBlob(t, s, content, now.Add(-2*time.Hour)))
		totalBytes += int64(len(content))
	}

	// Budget of half the store: the low-water target is 0.45x, so the pass
	// must delete old blobs but never young ones.
	stats, err := s.GC(totalBytes/2, time.Hour)
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if got, want := stats.ScannedBlobs, int64(15); got != want {
		t.Errorf("ScannedBlobs=%d; want %d", got, want)
	}
	if stats.DeletedBlobs == 0 {
		t.Fatalf("GC deleted nothing; stats=%+v", stats)
	}
	for _, d := range young {
		if !s.Contains(d.Hash) {
			t.Errorf("young blob %s was deleted", d)
		}
	}
	// Deletion is oldest first: the survivors must be exactly the newest
	// suffix of the old blobs.
	survivors := 0
	for _, d := range old {
		if s.Contains(d.Hash) {
			survivors++
		}
	}
	for i, d := range old {
		if got, want := s.Contains(d.Hash), i >= len(old)-survivors; got != want {
			t.Errorf("old blob %d survival=%v; want %v (oldest must go first)", i, got, want)
		}
	}
}

func TestGCWithinBudgetIsNoop(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	now := time.Now()
	d := putLocalBlob(t, s, "the only blob", now.Add(-48*time.Hour))

	stats, err := s.GC(1<<20, time.Hour)
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if stats.DeletedBlobs != 0 {
		t.Errorf("DeletedBlobs=%d; want 0", stats.DeletedBlobs)
	}
	if !s.Contains(d.Hash) {
		t.Errorf("blob deleted although the store was within budget")
	}
}

func TestGCAgeFloor(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	now := time.Now()
	var young []digest.Digest
	for i := range 5 {
		young = append(young, putLocalBlob(t, s, fmt.Sprintf("young %d", i), now.Add(-time.Minute)))
	}

	// Budget zero, but everything is younger than the floor: nothing may go.
	stats, err := s.GC(0, time.Hour)
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if stats.DeletedBlobs != 0 {
		t.Errorf("DeletedBlobs=%d; want 0", stats.DeletedBlobs)
	}
	if got, want := stats.KeptYoung, int64(5); got != want {
		t.Errorf("KeptYoung=%d; want %d", got, want)
	}
	for _, d := range young {
		if !s.Contains(d.Hash) {
			t.Errorf("young blob %s was deleted", d)
		}
	}
}

func TestGCCleansStaleTempFiles(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root, "", nil, nil)
	tmpDir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(tmpDir, "temp_fetch_stale")
	fresh := filepath.Join(tmpDir, "temp_fetch_fresh")
	for _, p := range []string{stale, fresh} {
		if err := os.WriteFile(p, []byte("partial"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GC(1<<20, time.Hour); err != nil {
		t.Fatalf("GC: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale temp file survived GC")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh temp file was deleted: %v", err)
	}
}
