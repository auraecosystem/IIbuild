// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"go.chromium.org/build/hashigo/digest"
)

// writeStoreTemp writes content to a fresh temp file in the store's tmp dir
// and returns its path, ready to hand to publish.
func writeStoreTemp(t *testing.T, s *Store, content []byte) string {
	t.Helper()
	tmpDir := filepath.Join(s.root, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	f, err := os.CreateTemp(tmpDir, "temp_test_")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if _, err := f.Write(content); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return f.Name()
}

// TestPublishKeepsExistingGoodBlob checks that publishing over an already
// present, correct blob keeps the existing bytes and drops the new temp.
func TestPublishKeepsExistingGoodBlob(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)
	content := []byte("shared blob content")
	d := digest.Digest{Hash: hashOf(content), SizeBytes: int64(len(content))}

	if err := s.publish(writeStoreTemp(t, s, content), d); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	p, _ := s.PathFor(d.Hash)
	fi1, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat after first publish: %v", err)
	}

	tmp2 := writeStoreTemp(t, s, content)
	if err := s.publish(tmp2, d); err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if _, err := os.Stat(tmp2); !os.IsNotExist(err) {
		t.Errorf("second publish left its temp behind: %v", err)
	}
	if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, content) {
		t.Errorf("blob content = %q, %v; want %q", got, err, content)
	}
	// The kept blob's mtime was refreshed, not reset to the old one.
	fi2, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat after second publish: %v", err)
	}
	if fi2.ModTime().Before(fi1.ModTime()) {
		t.Errorf("mtime went backwards after keep: %v < %v", fi2.ModTime(), fi1.ModTime())
	}
}

func TestPublishRefreshesAgedExistingBlob(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)
	content := []byte("aged existing blob")
	d := digest.Digest{Hash: hashOf(content), SizeBytes: int64(len(content))}
	p, _ := s.PathFor(d.Hash)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(p, content, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatalf("Chtimes old: %v", err)
	}

	if err := s.publish(writeStoreTemp(t, s, content), d); err != nil {
		t.Fatalf("publish: %v", err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if age := time.Since(fi.ModTime()); age > time.Minute {
		t.Errorf("existing blob mtime age = %v, want fresh", age)
	}
}

// TestPublishRepairsPoisonedBlob checks that publishing over a same-size but
// poisoned existing blob replaces it with the verified content.
func TestPublishRepairsPoisonedBlob(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)
	correct := []byte("the correct bytes!!")
	d := digest.Digest{Hash: hashOf(correct), SizeBytes: int64(len(correct))}

	// Plant a poisoned same-size blob at the final path.
	p, _ := s.PathFor(d.Hash)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	poison := bytes.Repeat([]byte("X"), len(correct))
	if err := os.WriteFile(p, poison, 0644); err != nil {
		t.Fatalf("WriteFile poison: %v", err)
	}

	if err := s.publish(writeStoreTemp(t, s, correct), d); err != nil {
		t.Fatalf("publish over poison: %v", err)
	}
	if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, correct) {
		t.Errorf("blob content after repair = %q, %v; want %q", got, err, correct)
	}
}

// TestIngestConcurrentWriterNeverPublishesWrongBytes stresses the
// copy-then-verify path: a writer keeps rewriting the source inode through an
// open fd while Ingest runs. Whatever the interleaving, the store must never
// end up with bytes at a hash path that do not match that hash.
func TestIngestConcurrentWriterNeverPublishesWrongBytes(t *testing.T) {
	c0 := bytes.Repeat([]byte("A"), 4096)
	c1 := bytes.Repeat([]byte("B"), 4096)
	d0 := digest.Digest{Hash: hashOf(c0), SizeBytes: int64(len(c0))}

	for i := range 100 {
		s := NewStore(t.TempDir(), "", nil, nil)
		srcDir := t.TempDir()
		src := filepath.Join(srcDir, "out.bin")
		if err := os.WriteFile(src, c0, 0644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		f, err := os.OpenFile(src, os.O_WRONLY, 0644)
		if err != nil {
			t.Fatalf("OpenFile: %v", err)
		}

		var wg sync.WaitGroup
		wg.Go(func() {
			// Rewrite the inode the writer still holds open, so the copy
			// can observe a mix of old and new bytes.
			payload := c1
			if i%2 == 0 {
				payload = c0
			}
			_, _ = f.WriteAt(payload, 0)
		})

		_ = s.Ingest(srcDir, "out.bin", d0)
		wg.Wait()
		_ = f.Close()

		// Invariant: if a blob exists at path H0, its bytes hash to H0.
		p, _ := s.PathFor(d0.Hash)
		if got, err := os.ReadFile(p); err == nil {
			if hashOf(got) != d0.Hash {
				t.Fatalf("iter %d: store holds wrong bytes at %s (hash %s != %s)", i, p, hashOf(got), d0.Hash)
			}
		}
	}
}

// TestIngestKeepsSourceReadableUntilPublished pins the promise a consumer of
// the mount depends on: from the moment siso registers an output until the
// blob is in the store, the bytes must be readable somewhere the VFS looks.
// The node is already CAS-backed at that point, so a source that disappears
// before the blob is published leaves a window where a read finds nothing
// locally and falls through to the remote CAS, which never had these bytes.
func TestIngestKeepsSourceReadableUntilPublished(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	upper := filepath.Join(t.TempDir(), "upper")
	relPath := filepath.Join("obj", "sub", "out.o")
	srcPath := filepath.Join(upper, relPath)
	content := []byte("locally produced output")
	if err := os.MkdirAll(filepath.Dir(srcPath), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(srcPath, content, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	d := digest.Digest{Hash: hashOf(content), SizeBytes: int64(len(content))}

	// publish stamps the CAS temp just before it lands at its final path, so
	// this fires while the blob is not yet published.
	var midIngest error
	s.chtimes = func(path string, atime, mtime time.Time) error {
		if strings.HasPrefix(filepath.Base(path), "temp_") {
			if got, err := os.ReadFile(srcPath); err != nil {
				midIngest = fmt.Errorf("source unreadable mid-ingest: %w", err)
			} else if !bytes.Equal(got, content) {
				midIngest = fmt.Errorf("source content mid-ingest = %q, want %q", got, content)
			}
		}
		return os.Chtimes(path, atime, mtime)
	}

	if err := s.Ingest(upper, relPath, d); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if midIngest != nil {
		t.Error(midIngest)
	}
	// Once the blob is published the upper copy is redundant, and keeping it
	// would force every later read onto a direct-I/O handle.
	if _, err := os.Stat(srcPath); !os.IsNotExist(err) {
		t.Errorf("source still present after Ingest: %v", err)
	}
	p, _ := s.PathFor(d.Hash)
	if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, content) {
		t.Errorf("published blob = %q, %v; want %q", got, err, content)
	}
}

// TestIngestMismatchKeepsRewrittenSource checks that the stale-source cleanup
// on a digest mismatch never destroys a file that changed while Ingest was
// copying it: that content belongs to a writer, and Ingest's copy is the
// stale one.
func TestIngestMismatchKeepsRewrittenSource(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	upper := t.TempDir()
	srcPath := filepath.Join(upper, "out.bin")
	original := []byte("original bytes")
	if err := os.WriteFile(srcPath, original, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Rewrite the source after the copy has read it, but before Ingest
	// decides what to do about the mismatch.
	rewritten := []byte("rewritten by a concurrent action")
	s.afterIngestCopy = func() {
		if err := os.WriteFile(srcPath, rewritten, 0644); err != nil {
			t.Errorf("rewrite source: %v", err)
		}
	}

	want := digest.Digest{Hash: hashOf([]byte("something else")), SizeBytes: int64(len(original))}
	var mism *DigestMismatchError
	if err := s.Ingest(upper, "out.bin", want); !errors.As(err, &mism) {
		t.Fatalf("Ingest = %v, want *DigestMismatchError", err)
	}
	if got, err := os.ReadFile(srcPath); err != nil || !bytes.Equal(got, rewritten) {
		t.Errorf("source after mismatch = %q, %v; want the rewritten content %q", got, err, rewritten)
	}
}

// TestIngestConcurrentSameDirectorySucceeds covers the shape a real build
// produces: outputs keep arriving in one deep directory while earlier
// ingests of neighbouring files are still finishing. Every ingest must
// publish; none may fail because another one is working in the same
// directory.
func TestIngestConcurrentSameDirectorySucceeds(t *testing.T) {
	const (
		workers      = 8
		perWorker    = 100
		total        = workers * perWorker
		relDirectory = "obj/third_party/libjpeg_turbo/simd_asm"
	)
	s := NewStore(t.TempDir(), "", nil, nil)
	upper := filepath.Join(t.TempDir(), "upper")
	dir := filepath.FromSlash(relDirectory)
	if err := os.MkdirAll(filepath.Join(upper, dir), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	contents := make([][]byte, total)
	relPaths := make([]string, total)
	for i := range total {
		contents[i] = fmt.Appendf(nil, "output number %d", i)
		relPaths[i] = filepath.Join(dir, fmt.Sprintf("out%d.o.d", i))
		if err := os.WriteFile(filepath.Join(upper, relPaths[i]), contents[i], 0644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}

	start := make(chan struct{})
	var ready, wg sync.WaitGroup
	ready.Add(workers)
	errs := make([]error, total)
	for w := range workers {
		wg.Go(func() {
			ready.Done()
			<-start
			for i := w * perWorker; i < (w+1)*perWorker; i++ {
				d := digest.Digest{Hash: hashOf(contents[i]), SizeBytes: int64(len(contents[i]))}
				errs[i] = s.Ingest(upper, relPaths[i], d)
			}
		})
	}
	ready.Wait()
	close(start)
	wg.Wait()

	failed := 0
	for i, err := range errs {
		if err != nil {
			if failed++; failed <= 5 {
				t.Errorf("Ingest(%s) = %v", relPaths[i], err)
			}
			continue
		}
		p, _ := s.PathFor(hashOf(contents[i]))
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, contents[i]) {
			t.Errorf("blob for %s = %q, %v; want %q", relPaths[i], got, err, contents[i])
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d concurrent ingests failed", failed, total)
	}
}

func TestIngestOperationalFailureRestoresSource(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	storeRoot := filepath.Join(parent, "store")
	if err := os.WriteFile(storeRoot, []byte("not a directory"), 0644); err != nil {
		t.Fatalf("WriteFile store root: %v", err)
	}
	s := NewStore(storeRoot, "", nil, nil)
	upper := filepath.Join(parent, "upper")
	if err := os.MkdirAll(upper, 0755); err != nil {
		t.Fatalf("MkdirAll upper: %v", err)
	}
	content := []byte("keep me")
	if err := os.WriteFile(filepath.Join(upper, "out"), content, 0644); err != nil {
		t.Fatalf("WriteFile source: %v", err)
	}

	err := s.Ingest(upper, "out", digest.Digest{Hash: hashOf(content), SizeBytes: int64(len(content))})
	if err == nil {
		t.Fatalf("Ingest succeeded, want operational failure")
	}
	if got, err := os.ReadFile(filepath.Join(upper, "out")); err != nil || !bytes.Equal(got, content) {
		t.Errorf("restored source = %q, %v; want %q", got, err, content)
	}
}

func TestIngestRejectsNonLocalPath(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)
	upper := t.TempDir()
	for _, relPath := range []string{"", ".", "../out", "a/../out", "/out"} {
		if err := s.Ingest(upper, relPath, digest.Digest{Hash: hashOf(nil)}); err == nil {
			t.Errorf("Ingest(%q) succeeded, want invalid path error", relPath)
		}
	}
}

func TestDiskHitChtimesFailureIsNotTracked(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)
	content := []byte("disk hit")
	hash := hashOf(content)
	p, _ := s.PathFor(hash)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(p, content, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	s.chtimes = func(string, time.Time, time.Time) error { return errors.New("injected chtimes error") }

	if _, err := s.FilePath(t.Context(), hash, int64(len(content))); err == nil {
		t.Fatalf("FilePath succeeded, want chtimes error")
	}
	if s.tracker.fresh(hash, time.Hour) {
		t.Errorf("blob tracked after failed Chtimes")
	}
}

func TestPublishExistingChtimesFailureIsNotTracked(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), "", nil, nil)
	content := []byte("existing blob")
	d := digest.Digest{Hash: hashOf(content), SizeBytes: int64(len(content))}
	p, _ := s.PathFor(d.Hash)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(p, content, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	s.chtimes = func(path string, atime, mtime time.Time) error {
		if path == p {
			return errors.New("injected chtimes error")
		}
		return os.Chtimes(path, atime, mtime)
	}

	if err := s.publish(writeStoreTemp(t, s, content), d); err == nil {
		t.Fatalf("publish succeeded, want chtimes error")
	}
	if s.tracker.fresh(d.Hash, time.Hour) {
		t.Errorf("blob tracked after failed Chtimes")
	}
}

func TestDiskHitTakesCacheLock(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	content := []byte("serialized disk hit")
	hash := hashOf(content)
	p, _ := s.PathFor(hash)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(p, content, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.gcLockPath()), 0755); err != nil {
		t.Fatalf("MkdirAll lock dir: %v", err)
	}
	lf, err := os.OpenFile(s.gcLockPath(), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		t.Fatalf("OpenFile lock: %v", err)
	}
	defer lf.Close()
	if err := unix.Flock(int(lf.Fd()), unix.LOCK_EX); err != nil {
		t.Fatalf("Flock: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.FilePath(t.Context(), hash, int64(len(content)))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("FilePath completed while cache was locked: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	_ = unix.Flock(int(lf.Fd()), unix.LOCK_UN)
	if err := <-done; err != nil {
		t.Fatalf("FilePath after unlock: %v", err)
	}
}

// TestDiskHitsShareCacheLock verifies that independent revalidations can run
// concurrently while both exclude an exclusive GC pass.
func TestDiskHitsShareCacheLock(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	type blob struct {
		hash string
		size int64
	}
	blobs := make([]blob, 2)
	for i := range blobs {
		content := fmt.Appendf(nil, "shared disk hit %d", i)
		hash := hashOf(content)
		p, err := s.PathFor(hash)
		if err != nil {
			t.Fatalf("PathFor: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(p, content, 0644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		blobs[i] = blob{hash: hash, size: int64(len(content))}
	}

	entered := make(chan struct{}, len(blobs))
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()
	s.chtimes = func(string, time.Time, time.Time) error {
		entered <- struct{}{}
		<-release
		return nil
	}

	done := make(chan error, len(blobs))
	for _, bl := range blobs {
		go func() {
			_, err := s.FilePath(t.Context(), bl.hash, bl.size)
			done <- err
		}()
	}

	for range blobs {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			releaseAll()
			for range blobs {
				<-done
			}
			t.Fatal("disk-hit revalidations did not enter concurrently")
		}
	}
	releaseAll()
	for range blobs {
		if err := <-done; err != nil {
			t.Errorf("FilePath: %v", err)
		}
	}
}

// TestPublishesShareCacheLock verifies that independent atomic publications
// overlap while both exclude an exclusive GC pass.
func TestPublishesShareCacheLock(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	contents := [][]byte{[]byte("first publish"), []byte("second publish")}
	temps := make([]string, len(contents))
	digests := make([]digest.Digest, len(contents))
	for i, content := range contents {
		temps[i] = writeStoreTemp(t, s, content)
		digests[i] = digest.Digest{Hash: hashOf(content), SizeBytes: int64(len(content))}
	}

	entered := make(chan struct{}, len(contents))
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()
	s.chtimes = func(path string, atime, mtime time.Time) error {
		if strings.HasPrefix(filepath.Base(path), "temp_test_") {
			entered <- struct{}{}
			<-release
		}
		return os.Chtimes(path, atime, mtime)
	}

	done := make(chan error, len(contents))
	for i := range contents {
		go func() { done <- s.publish(temps[i], digests[i]) }()
	}
	for range contents {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			releaseAll()
			for range contents {
				<-done
			}
			t.Fatal("publications did not enter concurrently")
		}
	}
	releaseAll()
	for range contents {
		if err := <-done; err != nil {
			t.Errorf("publish: %v", err)
		}
	}
}

// TestCacheLockBoundsFlockAcquisition verifies that a blocked cross-process
// lock can pin at most one goroutine in the flock syscall.
func TestCacheLockBoundsFlockAcquisition(t *testing.T) {
	const callers = 64
	s := NewStore(t.TempDir(), "", nil, nil)
	start := make(chan struct{})
	release := make(chan struct{})
	firstEntered := make(chan struct{})
	var firstOnce sync.Once
	var ready sync.WaitGroup
	ready.Add(callers)
	var active atomic.Int64
	s.flock = func(int, int) error {
		active.Add(1)
		firstOnce.Do(func() { close(firstEntered) })
		<-release
		active.Add(-1)
		return nil
	}

	done := make(chan error, callers)
	for range callers {
		go func() {
			ready.Done()
			<-start
			done <- s.withCacheLock(cacheLockShared, func() error { return nil })
		}()
	}
	ready.Wait()
	close(start)
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("no flock acquisition started")
	}
	time.Sleep(100 * time.Millisecond)
	got := active.Load()
	close(release)
	for range callers {
		if err := <-done; err != nil {
			t.Errorf("withCacheLock: %v", err)
		}
	}
	if got != 1 {
		t.Errorf("concurrent flock acquisitions = %d, want 1", got)
	}
}

// TestCacheLockSerializesPublish checks that publish blocks while the
// cache-wide lock is held elsewhere (a GC pass), so a blob cannot land
// between GC's mtime snapshot and its deletes. This covers the disk-hit path
// too, which takes the same lock.
func TestCacheLockSerializesPublish(t *testing.T) {
	s := NewStore(t.TempDir(), "", nil, nil)
	content := []byte("serialized blob")
	d := digest.Digest{Hash: hashOf(content), SizeBytes: int64(len(content))}
	tmp := writeStoreTemp(t, s, content)

	// Hold the cache lock the way a GC pass would.
	if err := os.MkdirAll(filepath.Join(s.root, "tmp"), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	lf, err := os.OpenFile(s.gcLockPath(), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		t.Fatalf("OpenFile lock: %v", err)
	}
	defer lf.Close()
	if err := unix.Flock(int(lf.Fd()), unix.LOCK_EX); err != nil {
		t.Fatalf("Flock: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- s.publish(tmp, d) }()

	select {
	case err := <-done:
		t.Fatalf("publish completed while cache was locked (err=%v), want it blocked", err)
	case <-time.After(200 * time.Millisecond):
		// Still blocked on the lock, as required.
	}

	// Release the lock; publish must now complete and the blob must appear.
	_ = unix.Flock(int(lf.Fd()), unix.LOCK_UN)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("publish after unlock: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("publish did not complete after unlock")
	}
	p, _ := s.PathFor(d.Hash)
	if _, err := os.Stat(p); err != nil {
		t.Errorf("blob missing after publish: %v", err)
	}
}
