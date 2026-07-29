// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package cas implements the local content-addressed store of sitc-vfs: a
// sharded on-disk cache of blobs, filled on demand from RBE CAS.
package cas

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/retry"

	"go.chromium.org/build/sitc/internal/logf"
	"go.chromium.org/build/sitc/metrics"
)

// tracker remembers which blobs are already on disk and when they were
// last validated, so that repeated FilePath calls avoid the stat syscall.
// Sharded by the first hash byte.
type tracker struct {
	mu    [256]sync.RWMutex
	state [256]map[string]time.Time
}

func newTracker() *tracker {
	t := &tracker{}
	for i := range 256 {
		t.state[i] = make(map[string]time.Time)
	}
	return t
}

// add records the blob as present and just validated.
func (t *tracker) add(hash string) {
	if len(hash) < 2 {
		return
	}
	shard := hash[0]
	t.mu[shard].Lock()
	t.state[shard][hash] = time.Now()
	t.mu[shard].Unlock()
}

// fresh reports whether the blob was validated on disk within maxAge.
func (t *tracker) fresh(hash string, maxAge time.Duration) bool {
	if len(hash) < 2 {
		return false
	}
	shard := hash[0]
	t.mu[shard].RLock()
	ts, ok := t.state[shard][hash]
	t.mu[shard].RUnlock()
	return ok && time.Since(ts) < maxAge
}

// Store is a local sharded CAS cache backed by a remote RBE CAS.
type Store struct {
	root    string
	mock    string
	client  *reapi.Client
	metrics *metrics.Metrics

	tracker    *tracker
	fetchGroup singleflight.Group
	batch      *batcher
	chtimes    func(string, time.Time, time.Time) error
	flock      func(int, int) error

	// afterIngestCopy, when set, runs in Ingest between reading the source
	// and acting on the result. Tests use it to simulate a writer that
	// rewrites the source underneath an ingest.
	afterIngestCopy func()

	// cacheMu mirrors the shared/exclusive cross-process cache lock. flockMu
	// bounds blocking flock acquisition to one OS thread per Store.
	cacheMu sync.RWMutex
	flockMu sync.Mutex

	// trackerRefresh is how long a tracker entry is served without a
	// stat. Each revalidation also touches the blob's mtime, so keeping
	// this well below the GC minAge floor (one hour) guarantees another
	// daemon's GC never deletes a blob we are still serving.
	trackerRefresh time.Duration

	// prefetchMaxFileSize makes Prefetch skip blobs larger than this many
	// bytes; 0 means no limit. Set before serving, read concurrently.
	prefetchMaxFileSize int64
}

// SetPrefetchMaxFileSize caps the blob size Prefetch will fetch. Larger
// blobs are skipped and fetched on demand instead. Must be called before
// the store serves concurrent requests.
func (s *Store) SetPrefetchMaxFileSize(n int64) {
	s.prefetchMaxFileSize = n
}

// NewStore creates a Store rooted at root. mock is an optional local
// directory used as a fallback CAS for testing (blobs stored as plain files
// named by hash). client may be nil, in which case remote fetches fail.
func NewStore(root, mock string, client *reapi.Client, m *metrics.Metrics) *Store {
	if m == nil {
		m = metrics.New()
	}
	s := &Store{
		root:    root,
		mock:    mock,
		client:  client,
		metrics: m,
		tracker: newTracker(),
		chtimes: os.Chtimes,
		flock:   unix.Flock,
		// Must stay well below the GC minAge floor (one hour), see the
		// field comment.
		trackerRefresh: 10 * time.Minute,
	}
	s.batch = newBatcher(s)
	return s
}

// PathFor returns the sharded path of a blob inside the store. The blob may
// or may not exist there. The hash must be a full lowercase SHA-256 hex
// string; anything else is rejected so a crafted hash can never produce a
// path outside the store root.
func (s *Store) PathFor(digestHash string) (string, error) {
	if !isSHA256Hex(digestHash) {
		return "", fmt.Errorf("invalid digest: %q", digestHash)
	}
	return filepath.Join(s.root, digestHash[:2], digestHash[2:]), nil
}

// isSHA256Hex reports whether s is a 64-character lowercase hex string.
func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Contains reports whether the blob exists in the store on disk.
func (s *Store) Contains(digestHash string) bool {
	if s.tracker.fresh(digestHash, s.trackerRefresh) {
		return true
	}
	p, err := s.PathFor(digestHash)
	if err != nil {
		return false
	}
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}

// DigestMismatchError reports that a file's content did not match the digest
// it was registered under. Ingest returns it when the local bytes are stale
// or were mutated while being copied into the store.
type DigestMismatchError struct {
	Want    digest.Digest
	GotHash string
	GotSize int64
}

func (e *DigestMismatchError) Error() string {
	return fmt.Sprintf("digest mismatch: registered %s/%d, got %s/%d",
		e.Want.Hash, e.Want.SizeBytes, e.GotHash, e.GotSize)
}

// gcLockPath is the cache-wide lock file. It lives in tmp/ so the GC scan
// skips it, and cleanTmp only removes temp_* files, so it is never deleted.
func (s *Store) gcLockPath() string {
	return filepath.Join(s.root, "tmp", "gc.lock")
}

type cacheLockMode int

const (
	cacheLockShared    cacheLockMode = unix.LOCK_SH
	cacheLockExclusive cacheLockMode = unix.LOCK_EX
)

// withCacheLock runs fn behind the cache-wide GC barrier. Shared holders may
// revalidate or publish concurrently; exclusive holders run GC or repair a
// corrupt final path. flockMu is held only while acquiring flock, so at most
// one goroutine can block in the syscall without serializing shared work.
func (s *Store) withCacheLock(mode cacheLockMode, fn func() error) error {
	switch mode {
	case cacheLockShared:
		s.cacheMu.RLock()
		defer s.cacheMu.RUnlock()
	case cacheLockExclusive:
		s.cacheMu.Lock()
		defer s.cacheMu.Unlock()
	default:
		panic(fmt.Sprintf("invalid cache lock mode %d", mode))
	}

	f, err := s.acquireCacheLock(mode)
	if err != nil {
		return err
	}
	defer f.Close()
	return fn()
}

func (s *Store) acquireCacheLock(mode cacheLockMode) (*os.File, error) {
	s.flockMu.Lock()
	defer s.flockMu.Unlock()

	if err := os.MkdirAll(filepath.Join(s.root, "tmp"), 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.gcLockPath(), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, err
	}
	if err := s.flock(int(f.Fd()), int(mode)); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// publish atomically moves the fully-written, verified temp file at tmpPath to
// the blob's final store path and records it in the tracker. It holds the
// cache lock for the whole final-path critical section. tmpPath is consumed:
// renamed into place on success, removed on any error. On an existing blob it
// re-hashes (size alone cannot tell a same-size poisoned blob apart): a
// matching blob is kept and its mtime refreshed, a poisoned one is replaced.
func (s *Store) publish(tmpPath string, d digest.Digest) error {
	finalPath, err := s.PathFor(d.Hash)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(finalPath), 0755); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	defer os.Remove(tmpPath) // no-op once renamed away
	var needsRepair bool
	if err := s.withCacheLock(cacheLockShared, func() error {
		var err error
		needsRepair, err = s.publishNoReplaceLocked(tmpPath, finalPath, d)
		return err
	}); err != nil || !needsRepair {
		return err
	}

	return s.withCacheLock(cacheLockExclusive, func() error {
		needsRepair, err := s.publishNoReplaceLocked(tmpPath, finalPath, d)
		if err != nil || !needsRepair {
			return err
		}
		if err := os.Remove(finalPath); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, finalPath); err != nil {
			return err
		}
		s.tracker.add(d.Hash)
		return nil
	})
}

// publishNoReplaceLocked publishes a new blob or accepts an existing good
// blob. It reports needsRepair for an existing poisoned final path.
func (s *Store) publishNoReplaceLocked(tmpPath, finalPath string, d digest.Digest) (needsRepair bool, err error) {
	// Stamp the mtime immediately before publication so the blob lands
	// looking fresh to the next GC pass.
	now := time.Now()
	if err := s.chtimes(tmpPath, now, now); err != nil {
		return false, err
	}
	err = unix.Renameat2(unix.AT_FDCWD, tmpPath, unix.AT_FDCWD, finalPath, unix.RENAME_NOREPLACE)
	switch {
	case err == nil:
		s.tracker.add(d.Hash)
		return false, nil
	case errors.Is(err, unix.EEXIST):
		ok, verr := verifyBlob(finalPath, d)
		if verr != nil {
			return false, verr
		}
		if !ok {
			return true, nil
		}
		if err := s.chtimes(finalPath, now, now); err != nil {
			return false, err
		}
		s.tracker.add(d.Hash)
		return false, nil
	default:
		return false, fmt.Errorf("failed to publish blob %s: %w", d.Hash, err)
	}
}

// publishCopy copies an existing source file (a mock-CAS blob or a fetched
// directory proto) into a fresh CAS temp and publishes it under d.
func (s *Store) publishCopy(srcPath string, d digest.Digest) error {
	tmpDir := filepath.Join(s.root, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(tmpDir, "temp_copy_")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	in, err := os.Open(srcPath)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	_, cerr := io.Copy(tmp, in)
	_ = in.Close()
	if closeErr := tmp.Close(); cerr == nil {
		cerr = closeErr
	}
	if cerr != nil {
		_ = os.Remove(tmpPath)
		return cerr
	}
	return s.publish(tmpPath, d)
}

// Ingest moves an upper file's content into the store under wantDigest.
//
// The blob is published before the source is removed. Siso has already
// registered the path by the time this runs, so the node is CAS-backed: a
// reader that finds neither an upper file nor a published blob falls through
// to the remote CAS, which never held these locally produced bytes. Copying
// first and removing afterwards keeps the content readable at every instant.
//
// Everything is read through one descriptor opened here, so the bytes that
// are hashed, published and finally removed are provably the same file. A
// concurrent writer cannot poison the store: the copy is hashed as it is
// written and published only if it matches the registration, so mutated bytes
// yield a DigestMismatchError instead of a wrong blob.
func (s *Store) Ingest(upperRoot, relPath string, wantDigest digest.Digest) error {
	if !isSHA256Hex(wantDigest.Hash) {
		return fmt.Errorf("invalid digest: %q", wantDigest.Hash)
	}
	if err := validateRelPath(relPath); err != nil {
		return err
	}
	srcPath := filepath.Join(upperRoot, relPath)
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("failed to open source %s: %w", srcPath, err)
	}
	defer src.Close()
	ingested, err := src.Stat()
	if err != nil {
		return fmt.Errorf("failed to inspect source %s: %w", srcPath, err)
	}

	tmpDir := filepath.Join(s.root, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return fmt.Errorf("failed to create CAS temp directory: %w", err)
	}
	casTmp, err := os.CreateTemp(tmpDir, "temp_ingest_")
	if err != nil {
		return fmt.Errorf("failed to create CAS temp: %w", err)
	}
	casTmpPath := casTmp.Name()
	gotHash, gotSize, copyErr := hashCopy(src, casTmp)
	if closeErr := casTmp.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(casTmpPath)
		return fmt.Errorf("failed to copy source %s: %w", srcPath, copyErr)
	}
	if s.afterIngestCopy != nil {
		s.afterIngestCopy()
	}

	if gotHash != wantDigest.Hash || gotSize != wantDigest.SizeBytes {
		_ = os.Remove(casTmpPath)
		// These bytes are not what siso registered, typically a leftover
		// from an earlier session in a reused upper directory. Reads prefer
		// the upper layer without hashing it, so leaving the file in place
		// would shadow the correct content on every read.
		mismatch := &DigestMismatchError{Want: wantDigest, GotHash: gotHash, GotSize: gotSize}
		if err := removeIfUnchanged(srcPath, ingested); err != nil {
			return errors.Join(mismatch, err)
		}
		return mismatch
	}
	if err := s.publish(casTmpPath, wantDigest); err != nil {
		return err
	}
	// The content is in the store now, so the upper copy can go. Reads of a
	// CAS blob keep the kernel page cache, which an upper file cannot offer:
	// upper handles are direct I/O, and the kernel refuses to mmap those.
	return removeIfUnchanged(srcPath, ingested)
}

// removeIfUnchanged deletes path if it is still the file described by
// ingested, which was measured on the descriptor the content was read from.
// A path that now names different bytes belongs to a writer and is left
// alone: that content, not the ingested copy, is the current one.
func removeIfUnchanged(path string, ingested os.FileInfo) error {
	current, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to re-inspect source %s: %w", path, err)
	}
	if !os.SameFile(ingested, current) || current.Size() != ingested.Size() || !current.ModTime().Equal(ingested.ModTime()) {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove ingested source %s: %w", path, err)
	}
	return nil
}

func validateRelPath(relPath string) error {
	if relPath == "" || relPath == "." || filepath.Clean(relPath) != relPath || !filepath.IsLocal(relPath) {
		return fmt.Errorf("invalid relative path %q: must be clean and stay inside the upper directory", relPath)
	}
	return nil
}

// hashCopy streams the rest of src into dst, returning the SHA-256 hex hash
// and byte count of what was written.
func hashCopy(src io.Reader, dst *os.File) (hash string, size int64, err error) {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), src)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// verifyBlob reports whether the regular file at path has exactly digest d
// (size and SHA-256 hash). A non-regular file or a hash/size mismatch returns
// ok=false; an I/O error is returned.
func verifyBlob(path string, d digest.Digest) (ok bool, err error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() || fi.Size() != d.SizeBytes {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == d.Hash, nil
}

// FilePath returns the local path of the blob, fetching it from the remote
// CAS on a cache miss. Concurrent calls for the same digest share one fetch.
func (s *Store) FilePath(ctx context.Context, digestHash string, sizeBytes int64) (string, error) {
	p, err, _ := s.fetchGroup.Do(digestHash, func() (any, error) {
		return s.fetchFile(ctx, digestHash, sizeBytes, true)
	})
	if err != nil {
		return "", err
	}
	return p.(string), nil
}

// Prefetch ensures the blob is in the store without any urgency: small
// blobs may wait in the batcher until a fuller batch has assembled. It
// bypasses the singleflight group on purpose: a lazily queued fetch must
// not make an urgent FilePath for the same digest wait outside the
// batcher, where its urgency could not promote the queued fetch. The
// batcher deduplicates small-blob fetches itself.
func (s *Store) Prefetch(ctx context.Context, digestHash string, sizeBytes int64) error {
	if max := s.prefetchMaxFileSize; max > 0 && sizeBytes > max {
		s.metrics.Record("prefetch_skip_large", 0, sizeBytes)
		return nil
	}
	_, err := s.fetchFile(ctx, digestHash, sizeBytes, false)
	return err
}

// fetchFile fetches the file content from RBE-CAS using Siso reapi on-demand.
func (s *Store) fetchFile(ctx context.Context, digestHash string, sizeBytes int64, urgent bool) (string, error) {
	t0 := time.Now()
	var fetched bool
	defer func() {
		if fetched {
			s.metrics.Record("cas_fetch", time.Since(t0), sizeBytes)
		}
	}()
	finalPath, err := s.PathFor(digestHash)
	if err != nil {
		return "", err
	}

	// 1. Check In-Memory Cache Tracker (Zero Syscalls). Entries expire
	// after trackerRefresh so a blob another daemon's GC unlinked is
	// noticed instead of served as a dead path.
	if s.tracker.fresh(digestHash, s.trackerRefresh) {
		return finalPath, nil
	}

	// 2. Check Physical Disk Cache (on tracker miss or expiry). Shared
	// revalidations exclude GC without serializing independent hits.
	var hit, needsRepair bool
	if err := s.withCacheLock(cacheLockShared, func() error {
		fi, err := os.Lstat(finalPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil // miss; fall through to the fetch below
			}
			return fmt.Errorf("stat cache blob %s: %w", finalPath, err)
		}
		if fi.Mode().IsRegular() && fi.Size() == sizeBytes {
			// The tracker makes this a once-per-refresh-interval event.
			// The chtimes keeps mtime usable as an LRU signal for GC and,
			// because the interval is below the GC minAge floor, marks the
			// blob as in use so no other daemon deletes it.
			now := time.Now()
			if err := s.chtimes(finalPath, now, now); err != nil {
				return fmt.Errorf("refresh cache blob %s: %w", finalPath, err)
			}
			s.tracker.add(digestHash)
			hit = true
			logf.Debugf("FUSE: Cache hit (disk)! Serving %s", finalPath)
			return nil
		}
		needsRepair = true
		return nil
	}); err != nil {
		return "", err
	}
	if hit {
		return finalPath, nil
	}
	if needsRepair {
		if err := s.withCacheLock(cacheLockExclusive, func() error {
			fi, err := os.Lstat(finalPath)
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return fmt.Errorf("stat cache blob %s: %w", finalPath, err)
			}
			if fi.Mode().IsRegular() && fi.Size() == sizeBytes {
				now := time.Now()
				if err := s.chtimes(finalPath, now, now); err != nil {
					return fmt.Errorf("refresh cache blob %s: %w", finalPath, err)
				}
				s.tracker.add(digestHash)
				hit = true
				return nil
			}
			logf.Warnf("FUSE: Cache file %s is not a regular file of size %d (mode %s, size %d). Deleting corrupted cache.", finalPath, sizeBytes, fi.Mode(), fi.Size())
			if err := os.Remove(finalPath); err != nil {
				return fmt.Errorf("remove corrupt cache entry %s: %w", finalPath, err)
			}
			return nil
		}); err != nil {
			return "", err
		}
		if hit {
			return finalPath, nil
		}
	}

	// 3. Cache Miss. Fetch from RBE-CAS.
	logf.Debugf("FUSE: Cache miss! Fetching %s (%d bytes) from RBE-CAS...", digestHash, sizeBytes)

	// Fallback to mock CAS if it exists there (for local testing/verification)
	if s.mock != "" {
		mockPath := filepath.Join(s.mock, digestHash)
		if fi, err := os.Stat(mockPath); err == nil && fi.Size() == sizeBytes {
			logf.Debugf("FUSE: Mock CAS hit! Copying %s from mock CAS %s", digestHash, mockPath)
			d := digest.Digest{Hash: digestHash, SizeBytes: sizeBytes}
			if err := s.publishCopy(mockPath, d); err == nil {
				return finalPath, nil
			} else {
				logf.Warnf("FUSE: Failed to copy from mock CAS: %v", err)
			}
		}
	}

	if s.client == nil {
		return "", fmt.Errorf("blob %s not in local cache and no remote CAS client configured", digestHash)
	}

	d := digest.Digest{Hash: digestHash, SizeBytes: sizeBytes}

	// Small blobs go through the batcher, which coalesces concurrent
	// fetches into single BatchReadBlobs calls and records their
	// cas_fetch metrics itself.
	if sizeBytes <= batchByteThreshold {
		if err := s.batch.fetch(ctx, d, urgent); err != nil {
			return "", err
		}
		return finalPath, nil
	}

	bgCtx := context.WithoutCancel(ctx)

	// 4. Ensure the tmp dir exists (publish creates the shard dir).
	tmpDir := filepath.Join(s.root, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create tmp dir: %w", err)
	}

	var tmpPath string
	err = retry.Do(bgCtx, func() error {
		rc, err := s.client.GetReader(bgCtx, d, "file")
		if err != nil {
			return fmt.Errorf("failed to fetch blob from RBE-CAS: %w", err)
		}
		defer rc.Close()

		tmpFile, err := os.CreateTemp(tmpDir, "temp_fetch_")
		if err != nil {
			return fmt.Errorf("failed to create temp file: %w", err)
		}
		tmpPath = tmpFile.Name()

		cleanup := true
		defer func() {
			if cleanup {
				_ = tmpFile.Close()
				_ = os.Remove(tmpPath)
			}
		}()

		if _, err := io.Copy(tmpFile, rc); err != nil {
			return fmt.Errorf("failed to copy content from RBE-CAS: %w", err)
		}

		if err := tmpFile.Close(); err != nil {
			return fmt.Errorf("failed to close temp file: %w", err)
		}

		cleanup = false
		return nil
	})

	if err != nil {
		return "", err
	}

	if err := s.publish(tmpPath, d); err != nil {
		return "", err
	}

	logf.Debugf("FUSE: Successfully fetched and cached: %s", finalPath)
	fetched = true
	return finalPath, nil
}

// writeBlobFile atomically places fetched blob content into the store.
func (s *Store) writeBlobFile(d digest.Digest, data []byte) error {
	tmpDir := filepath.Join(s.root, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return fmt.Errorf("failed to create tmp dir: %w", err)
	}
	tmpFile, err := os.CreateTemp(tmpDir, "temp_fetch_")
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to write blob: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to close temp file: %w", err)
	}
	return s.publish(tmpPath, d)
}

// Directory returns the Directory proto for a directory digest, fetching it
// from the remote CAS and caching it on disk on a miss.
func (s *Store) Directory(ctx context.Context, d digest.Digest) (*rpb.Directory, error) {
	finalPath, err := s.PathFor(d.Hash)
	if err != nil {
		return nil, fmt.Errorf("invalid directory digest: %q", d.Hash)
	}

	var b []byte

	// 1. Check Directory Cache Hit
	if cachedBytes, readErr := os.ReadFile(finalPath); readErr == nil {
		b = cachedBytes
	} else {
		// 2. Cache miss: try the mock directory, then the remote CAS.
		if s.mock != "" {
			if mockBytes, mockErr := os.ReadFile(filepath.Join(s.mock, d.Hash)); mockErr == nil && int64(len(mockBytes)) == d.SizeBytes {
				logf.Debugf("FUSE: [Lazy] Mock CAS hit for Directory proto %s", d.Hash[:8])
				b = mockBytes
			}
		}
		if b == nil {
			logf.Debugf("FUSE: [Lazy] Cache miss! Fetching Directory proto %s (%d bytes) from RBE-CAS...", d.Hash[:8], d.SizeBytes)
			if s.client == nil {
				return nil, fmt.Errorf("directory %s not in local cache and no remote CAS client configured", d)
			}
			bgCtx := context.WithoutCancel(ctx)
			fetchedBytes, fetchErr := s.client.Get(bgCtx, d, "directory")
			if fetchErr != nil {
				return nil, fmt.Errorf("failed to fetch directory %s: %w", d, fetchErr)
			}
			b = fetchedBytes
		}

		// Write to the local CAS cache to share across workspaces. publish
		// takes the cache lock and verifies against a concurrent GC pass.
		tmpDir := filepath.Join(s.root, "tmp")
		if mkErr := os.MkdirAll(tmpDir, 0755); mkErr == nil {
			if tmpFile, tmpErr := os.CreateTemp(tmpDir, "temp_dir_"); tmpErr == nil {
				tmpPath := tmpFile.Name()
				_, werr := tmpFile.Write(b)
				cerr := tmpFile.Close()
				if werr == nil && cerr == nil {
					_ = s.publish(tmpPath, d)
				} else {
					_ = os.Remove(tmpPath)
				}
			}
		}
	}

	var dir rpb.Directory
	if err := proto.Unmarshal(b, &dir); err != nil {
		return nil, fmt.Errorf("failed to unmarshal directory %s: %w", d, err)
	}
	return &dir, nil
}
