// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestConcurrentAtomicRewrite mirrors how CPython's importlib rewrites a
// stale .pyc file: open a temp file next to the target with
// O_CREAT|O_EXCL|O_WRONLY, write the content, close, then rename it onto
// the target. The temp name is derived from id(path), so concurrent
// python processes regularly pick the SAME temp name and rely on O_EXCL
// to keep all but one writer out. Readers of the target must only ever
// see a complete file from a single writer.
func TestConcurrentAtomicRewrite(t *testing.T) {
	m := vfstest.Mount(t, vfstest.Options{})

	dir := filepath.Join(m.MountDir, "pkg", "__pycache__")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "mod.cpython-314.pyc")
	// All writers share one temp name, like colliding id(path) values.
	tmp := target + ".140737488346704"

	const (
		size       = 4096
		numWriters = 8
		numIters   = 200
	)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	errc := make(chan error, numWriters+8)

	for w := range numWriters {
		wg.Go(func() {
			buf := make([]byte, size)
			for i := range numIters {
				tag := byte(1 + (w*numIters+i)%250)
				for j := range buf {
					buf[j] = tag
				}
				fd, err := syscall.Open(tmp, syscall.O_CREAT|syscall.O_EXCL|syscall.O_WRONLY, 0644)
				if err != nil {
					if errors.Is(err, syscall.EEXIST) {
						continue // another writer owns the temp file
					}
					errc <- fmt.Errorf("writer %d: open temp: %w", w, err)
					return
				}
				// Write in chunks so a torn write has a window to be observed.
				ok := true
				for off := 0; off < size; off += 512 {
					if _, err := syscall.Pwrite(fd, buf[off:off+512], int64(off)); err != nil {
						errc <- fmt.Errorf("writer %d: write temp: %w", w, err)
						ok = false
						break
					}
				}
				if err := syscall.Close(fd); err != nil {
					errc <- fmt.Errorf("writer %d: close temp: %w", w, err)
					return
				}
				if !ok {
					return
				}
				// Both rename failures (temp already renamed away by a
				// colliding writer) and success are fine, like CPython
				// ignoring OSError from _write_atomic.
				_ = os.Rename(tmp, target)
			}
		})
	}

	var rg sync.WaitGroup
	for r := range 8 {
		rg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				f, err := os.Open(target)
				if err != nil {
					continue // not yet created
				}
				data, err := io.ReadAll(f)
				f.Close()
				if err != nil {
					errc <- fmt.Errorf("reader %d: read: %w", r, err)
					return
				}
				if len(data) != size {
					errc <- fmt.Errorf("reader %d: torn read: got %d bytes, want %d", r, len(data), size)
					return
				}
				tag := data[0]
				for j, b := range data {
					if b != tag {
						errc <- fmt.Errorf("reader %d: mixed generations: byte %d is %d, want %d", r, j, b, tag)
						return
					}
				}
			}
		})
	}

	wg.Wait()
	close(stop)
	rg.Wait()
	close(errc)
	for err := range errc {
		t.Error(err)
	}
}

// TestConcurrentAtomicRewriteRemoteBase is the same rewrite race, but the
// target starts out as a remote CAS file, like a stale corpus .pyc that
// every concurrent python action regenerates into the upper layer. Readers
// may see the complete remote content or one complete new generation,
// never a short or mixed read.
func TestConcurrentAtomicRewriteRemoteBase(t *testing.T) {
	const size = 4096

	tmpTree := t.TempDir()
	oldContent := bytes.Repeat([]byte{255}, size)
	oldSum := sha256.Sum256(oldContent)
	oldHash := hex.EncodeToString(oldSum[:])
	if err := os.WriteFile(filepath.Join(tmpTree, oldHash), oldContent, 0644); err != nil {
		t.Fatal(err)
	}
	putProto := func(m proto.Message) *rpb.Digest {
		raw, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		hash := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(tmpTree, hash), raw, 0644); err != nil {
			t.Fatal(err)
		}
		return &rpb.Digest{Hash: hash, SizeBytes: int64(len(raw))}
	}
	pycache := &rpb.Directory{Files: []*rpb.FileNode{{
		Name:   "mod.cpython-314.pyc",
		Digest: &rpb.Digest{Hash: oldHash, SizeBytes: size},
	}}}
	pkg := &rpb.Directory{Directories: []*rpb.DirectoryNode{{Name: "__pycache__", Digest: putProto(pycache)}}}
	rootPb := putProto(&rpb.Directory{Directories: []*rpb.DirectoryNode{{Name: "pkg", Digest: putProto(pkg)}}})

	m := vfstest.Mount(t, vfstest.Options{
		MockCAS:    true,
		RootDigest: digest.Digest{Hash: rootPb.Hash, SizeBytes: rootPb.SizeBytes},
	})
	entries, err := os.ReadDir(tmpTree)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.Link(filepath.Join(tmpTree, e.Name()), filepath.Join(m.MockDir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}

	target := filepath.Join(m.MountDir, "pkg", "__pycache__", "mod.cpython-314.pyc")
	tmp := target + ".140737488346704"

	// Pull the remote content through the mount first, like early build
	// steps validating the stale corpus pyc before regenerating it.
	pre, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(pre), size; got != want {
		t.Fatalf("remote pre-read: got %d bytes, want %d", got, want)
	}

	const (
		numWriters = 8
		numIters   = 200
	)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	errc := make(chan error, numWriters+8)

	for w := range numWriters {
		wg.Go(func() {
			buf := make([]byte, size)
			for i := range numIters {
				tag := byte(1 + (w*numIters+i)%250)
				for j := range buf {
					buf[j] = tag
				}
				fd, err := syscall.Open(tmp, syscall.O_CREAT|syscall.O_EXCL|syscall.O_WRONLY, 0644)
				if err != nil {
					if errors.Is(err, syscall.EEXIST) {
						continue
					}
					errc <- fmt.Errorf("writer %d: open temp: %w", w, err)
					return
				}
				ok := true
				for off := 0; off < size; off += 512 {
					if _, err := syscall.Pwrite(fd, buf[off:off+512], int64(off)); err != nil {
						errc <- fmt.Errorf("writer %d: write temp: %w", w, err)
						ok = false
						break
					}
				}
				if err := syscall.Close(fd); err != nil {
					errc <- fmt.Errorf("writer %d: close temp: %w", w, err)
					return
				}
				if !ok {
					return
				}
				_ = os.Rename(tmp, target)
			}
		})
	}

	var rg sync.WaitGroup
	for r := range 8 {
		rg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				f, err := os.Open(target)
				if err != nil {
					errc <- fmt.Errorf("reader %d: open: %w", r, err)
					return
				}
				data, err := io.ReadAll(f)
				f.Close()
				if err != nil {
					errc <- fmt.Errorf("reader %d: read: %w", r, err)
					return
				}
				if len(data) != size {
					errc <- fmt.Errorf("reader %d: torn read: got %d bytes, want %d", r, len(data), size)
					return
				}
				tag := data[0]
				for j, b := range data {
					if b != tag {
						errc <- fmt.Errorf("reader %d: mixed generations: byte %d is %d, want %d (tag 255 = remote)", r, j, b, tag)
						return
					}
				}
			}
		})
	}

	wg.Wait()
	close(stop)
	rg.Wait()
	close(errc)
	for err := range errc {
		t.Error(err)
	}
}

// TestRenameOverReplacesServedContent populates the kernel page cache
// from a remote-backed file, then renames a different-content file over
// it (the pyc regeneration pattern: corpus and regenerated files differ
// in size and content because pycs embed absolute paths). Every read
// after the rename must serve exactly the new content, never a mix of
// cached old pages and new bytes.
func TestRenameOverReplacesServedContent(t *testing.T) {
	oldContent := bytes.Repeat([]byte("corpus-page-content-"), 1024) // ~20KB, multiple pages
	m := mountRemoteTree(t, map[string][]byte{"mod.pyc": oldContent}, nil)

	p := filepath.Join(m.MountDir, "mod.pyc")
	// Populate the page cache with the remote content.
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("initial read: %v (len %d)", err, len(got))
	}

	// Regenerate: different size and content, written then renamed over.
	newContent := bytes.Repeat([]byte("regen-"), 4096) // ~24KB
	tmp := filepath.Join(m.MountDir, "mod.pyc.tmp123")
	if err := os.WriteFile(tmp, newContent, 0644); err != nil {
		t.Fatalf("WriteFile(tmp): %v", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	for i := range 3 {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %d after rename: %v", i, err)
		}
		if !bytes.Equal(got, newContent) {
			t.Fatalf("read %d after rename: got %dB (first 32: %q), want %dB of new content",
				i, len(got), got[:32], len(newContent))
		}
	}
}
