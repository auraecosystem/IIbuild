// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.chromium.org/build/sitc/internal/logf"
)

// GCStats summarizes one garbage collection pass.
type GCStats struct {
	ScannedBlobs int64 // blobs found in the store
	ScannedBytes int64 // their total size
	DeletedBlobs int64 // blobs removed
	DeletedBytes int64 // their total size
	KeptYoung    int64 // blobs over budget but younger than the age floor
}

// gcLowWaterRatio is how far below the budget a GC pass shrinks the store,
// so the next pass does not start right at the limit.
const gcLowWaterRatio = 0.9

// GC shrinks the store below maxBytes by deleting the least recently used
// blobs, oldest mtime first. Blobs younger than minAge are never deleted:
// another daemon sharing the cache may still serve them from a path it
// already resolved. Call before the store serves requests; a concurrent
// fetch could race the deletes. Stale temp files are removed as well.
func (s *Store) GC(maxBytes int64, minAge time.Duration) (GCStats, error) {
	var stats GCStats
	err := s.withCacheLock(cacheLockExclusive, func() error {
		var err error
		stats, err = s.gcLocked(maxBytes, minAge)
		return err
	})
	return stats, err
}

// gcLocked runs one GC pass while the cache lock is held, so no publisher can
// land a blob between this scan's mtime snapshot and its deletes.
func (s *Store) gcLocked(maxBytes int64, minAge time.Duration) (GCStats, error) {
	var stats GCStats
	t0 := time.Now()
	cutoff := t0.Add(-minAge)

	s.cleanTmp(cutoff)

	type blob struct {
		path  string
		size  int64
		mtime time.Time
	}
	var blobs []blob
	err := filepath.WalkDir(s.root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // a vanished entry is not an error for GC
		}
		if d.IsDir() {
			if p == filepath.Join(s.root, "tmp") {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		blobs = append(blobs, blob{path: p, size: info.Size(), mtime: info.ModTime()})
		stats.ScannedBlobs++
		stats.ScannedBytes += info.Size()
		return nil
	})
	if err != nil {
		return stats, err
	}
	if stats.ScannedBytes <= maxBytes {
		logf.Infof("FUSE: CAS GC: %d blobs / %d bytes within budget %d, nothing to do (%v)",
			stats.ScannedBlobs, stats.ScannedBytes, maxBytes, time.Since(t0))
		return stats, nil
	}

	sort.Slice(blobs, func(i, j int) bool { return blobs[i].mtime.Before(blobs[j].mtime) })
	target := int64(float64(maxBytes) * gcLowWaterRatio)
	remaining := stats.ScannedBytes
	for _, b := range blobs {
		if remaining <= target {
			break
		}
		if b.mtime.After(cutoff) {
			stats.KeptYoung++
			continue
		}
		if err := os.Remove(b.path); err != nil {
			if !os.IsNotExist(err) {
				logf.Warnf("FUSE: CAS GC: remove %s: %v", b.path, err)
			}
			continue
		}
		remaining -= b.size
		stats.DeletedBlobs++
		stats.DeletedBytes += b.size
	}
	logf.Infof("FUSE: CAS GC: scanned %d blobs / %d bytes, deleted %d blobs / %d bytes, kept %d young, budget %d (%v)",
		stats.ScannedBlobs, stats.ScannedBytes, stats.DeletedBlobs, stats.DeletedBytes, stats.KeptYoung, maxBytes, time.Since(t0))
	return stats, nil
}

// cleanTmp removes temp files older than the cutoff; they are leftovers of
// fetches interrupted by a crash.
func (s *Store) cleanTmp(cutoff time.Time) {
	tmpDir := filepath.Join(s.root, "tmp")
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "temp_") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(tmpDir, e.Name()))
	}
}
