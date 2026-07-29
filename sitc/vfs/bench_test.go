// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package vfs_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/sitc/vfs"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// The T1 microbenchmarks from the sitc benchmark strategy. They run
// against a real FUSE mount backed by the mock CAS, so they need /dev/fuse
// but no network. Run them with -count=10 and a range of -cpu values on a
// many-core host and compare with benchstat; results belong in the commit
// message of any change that claims a performance win.

const (
	benchBatch    = 256  // files per registered batch
	benchBlobSize = 4096 // bytes per seeded blob
	numBenchBlobs = 16   // distinct seeded blobs
)

type benchBlob struct {
	hash string
	size int64
}

// seedMockBlobs writes n distinct blobs into the mock CAS directory and
// returns their digests.
func seedMockBlobs(tb testing.TB, mockDir string, size int) []benchBlob {
	tb.Helper()
	blobs := make([]benchBlob, numBenchBlobs)
	for i := range blobs {
		content := make([]byte, size)
		copy(content, fmt.Sprintf("blob-%d-", i))
		sum := sha256.Sum256(content)
		hash := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(mockDir, hash), content, 0644); err != nil {
			tb.Fatalf("WriteFile: %v", err)
		}
		blobs[i] = benchBlob{hash: hash, size: int64(size)}
	}
	return blobs
}

// benchRegistrations builds one batch of registrations under a unique
// directory. Directory names are never reused (deleted names may live on in
// the kernel dentry cache).
func benchRegistrations(dir string, blobs []benchBlob) []vfs.FileRegistration {
	regs := make([]vfs.FileRegistration, benchBatch)
	for i := range regs {
		b := blobs[i%len(blobs)]
		regs[i] = vfs.FileRegistration{
			Path: fmt.Sprintf("%s/f%03d.o", dir, i),
			Hash: b.hash,
			Size: b.size,
		}
	}
	return regs
}

var benchDirSeq atomic.Uint64

func nextBenchDir(prefix string) string {
	return fmt.Sprintf("%s%06d", prefix, benchDirSeq.Add(1))
}

// BenchmarkRegisterFiles measures RegisterFiles batches (the treeMu +
// inode-creation path). Cleanup of the registered tree is untimed.
func BenchmarkRegisterFiles(b *testing.B) {
	m := vfstest.Mount(b, vfstest.Options{MockCAS: true})
	blobs := seedMockBlobs(b, m.MockDir, benchBlobSize)
	ctx := b.Context()

	for b.Loop() {
		dir := nextBenchDir("reg")
		regs := benchRegistrations(dir, blobs)
		for _, res := range m.VFS.RegisterFiles(ctx, regs) {
			if res.Err != nil {
				b.Fatalf("RegisterFiles %s: %v", res.Reg.Path, res.Err)
			}
		}
		b.StopTimer()
		if err := os.RemoveAll(filepath.Join(m.MountDir, dir)); err != nil {
			b.Fatalf("RemoveAll: %v", err)
		}
		b.StartTimer()
	}
	b.ReportMetric(benchBatch, "files/op")
}

// BenchmarkRegisterFilesParallel is the contended variant: every goroutine
// registers into its own directories, so the measured contention is the
// shared tree lock and inode creation, not path collisions.
func BenchmarkRegisterFilesParallel(b *testing.B) {
	m := vfstest.Mount(b, vfstest.Options{MockCAS: true})
	blobs := seedMockBlobs(b, m.MockDir, benchBlobSize)
	ctx := b.Context()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			dir := nextBenchDir("regp")
			regs := benchRegistrations(dir, blobs)
			for _, res := range m.VFS.RegisterFiles(ctx, regs) {
				if res.Err != nil {
					b.Errorf("RegisterFiles %s: %v", res.Reg.Path, res.Err)
					return
				}
			}
		}
	})
	b.ReportMetric(benchBatch, "files/op")
}

// buildBenchTree stores a remote tree of dirs*filesPerDir files in the mock
// CAS and returns the root digest and all file paths.
func buildBenchTree(tb testing.TB, mockDir string, dirs, filesPerDir int) (digest.Digest, []string) {
	tb.Helper()
	blobs := seedMockBlobs(tb, mockDir, benchBlobSize)
	putProto := func(m proto.Message) *rpb.Digest {
		raw, err := proto.Marshal(m)
		if err != nil {
			tb.Fatalf("Marshal: %v", err)
		}
		sum := sha256.Sum256(raw)
		hash := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(mockDir, hash), raw, 0644); err != nil {
			tb.Fatalf("WriteFile: %v", err)
		}
		return &rpb.Digest{Hash: hash, SizeBytes: int64(len(raw))}
	}

	var paths []string
	root := &rpb.Directory{}
	for d := range dirs {
		sub := &rpb.Directory{}
		for f := range filesPerDir {
			blob := blobs[(d*filesPerDir+f)%len(blobs)]
			name := fmt.Sprintf("f%03d.h", f)
			sub.Files = append(sub.Files, &rpb.FileNode{
				Name:   name,
				Digest: &rpb.Digest{Hash: blob.hash, SizeBytes: blob.size},
			})
			paths = append(paths, fmt.Sprintf("d%03d/%s", d, name))
		}
		root.Directories = append(root.Directories, &rpb.DirectoryNode{
			Name:   fmt.Sprintf("d%03d", d),
			Digest: putProto(sub),
		})
	}
	rd := putProto(root)
	return digest.Digest{Hash: rd.Hash, SizeBytes: rd.SizeBytes}, paths
}

// BenchmarkLookupStat measures the LOOKUP/GETATTR storm over a remote tree.
// All kernel cache timeouts are zero, so every stat reaches the daemon (the
// clang-shaped workload; with default timeouts the kernel would absorb
// everything after the first sweep).
// BenchmarkRegisterFilesParallelExistingDirs registers batches of new
// files into directories that already exist: the shape of a build
// registering outputs into per-target obj directories. This exercises
// the shared-treeMu fast path; BenchmarkRegisterFilesParallel exercises
// the directory-creating exclusive path.
func BenchmarkRegisterFilesParallelExistingDirs(b *testing.B) {
	m := vfstest.Mount(b, vfstest.Options{MockCAS: true})
	blobs := seedMockBlobs(b, m.MockDir, benchBlobSize)
	ctx := b.Context()

	const numDirs = 64
	dirs := make([]string, numDirs)
	for i := range dirs {
		dirs[i] = fmt.Sprintf("exd/dir%03d", i)
		if res := m.VFS.RegisterFiles(ctx, []vfs.FileRegistration{{
			Path: dirs[i] + "/seed.o", Hash: blobs[0].hash, Size: blobs[0].size,
		}}); res[0].Err != nil {
			b.Fatalf("seed RegisterFiles: %v", res[0].Err)
		}
	}
	b.ResetTimer()

	var seq atomic.Uint64
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			n := seq.Add(1)
			dir := dirs[int(n%numDirs)]
			regs := make([]vfs.FileRegistration, benchBatch)
			for i := range regs {
				bl := blobs[i%len(blobs)]
				regs[i] = vfs.FileRegistration{
					Path: fmt.Sprintf("%s/op%06d_f%03d.o", dir, n, i),
					Hash: bl.hash,
					Size: bl.size,
				}
			}
			for _, res := range m.VFS.RegisterFiles(ctx, regs) {
				if res.Err != nil {
					b.Errorf("RegisterFiles %s: %v", res.Reg.Path, res.Err)
					return
				}
			}
		}
	})
	b.ReportMetric(benchBatch, "files/op")
}

func BenchmarkLookupStat(b *testing.B) {
	tmp := b.TempDir()
	mockDir := filepath.Join(tmp, "mock-tree")
	if err := os.MkdirAll(mockDir, 0755); err != nil {
		b.Fatalf("MkdirAll: %v", err)
	}
	rootDigest, paths := buildBenchTree(b, mockDir, 16, 64)
	m := vfstest.Mount(b, vfstest.Options{
		MockCAS:    true,
		RootDigest: rootDigest,
		Cache:      &vfs.CacheConfig{},
	})
	// The tree protos live in a pre-built mock dir; link them into the
	// mount's mock dir so the store can fetch them.
	linkMockDir(b, mockDir, m.MockDir)

	b.RunParallel(func(pb *testing.PB) {
		var st unix.Stat_t
		for pb.Next() {
			for _, p := range paths {
				if err := unix.Lstat(filepath.Join(m.MountDir, p), &st); err != nil {
					b.Errorf("Lstat %s: %v", p, err)
					return
				}
			}
		}
	})
	b.ReportMetric(float64(len(paths)), "stats/op")
}

func linkMockDir(tb testing.TB, from, to string) {
	tb.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		tb.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if err := os.Link(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
			tb.Fatalf("Link: %v", err)
		}
	}
}

// BenchmarkOpenRead measures reading registered files through the mount.
// Every iteration registers fresh paths (fresh inodes, cold page cache)
// pointing at blobs that are already in the local store after the first
// iteration, so the measured path is FUSE open/read/release plus the local
// store, not the mock fetch.
func BenchmarkOpenRead(b *testing.B) {
	m := vfstest.Mount(b, vfstest.Options{MockCAS: true})
	blobs := seedMockBlobs(b, m.MockDir, 64*1024)
	ctx := b.Context()

	for b.Loop() {
		dir := nextBenchDir("read")
		regs := benchRegistrations(dir, blobs)
		for _, res := range m.VFS.RegisterFiles(ctx, regs) {
			if res.Err != nil {
				b.Fatalf("RegisterFiles %s: %v", res.Reg.Path, res.Err)
			}
		}
		for _, reg := range regs {
			if _, err := os.ReadFile(filepath.Join(m.MountDir, reg.Path)); err != nil {
				b.Fatalf("ReadFile %s: %v", reg.Path, err)
			}
		}
		b.StopTimer()
		if err := os.RemoveAll(filepath.Join(m.MountDir, dir)); err != nil {
			b.Fatalf("RemoveAll: %v", err)
		}
		b.StartTimer()
	}
	b.ReportMetric(benchBatch, "files/op")
}

// BenchmarkTeardownChurn measures the full register/realize/teardown cycle
// on the timed path (the kajiya churn benchmark shape): the cost of a
// short-lived tree coming and going under a live mount.
func BenchmarkTeardownChurn(b *testing.B) {
	m := vfstest.Mount(b, vfstest.Options{MockCAS: true})
	blobs := seedMockBlobs(b, m.MockDir, benchBlobSize)
	ctx := b.Context()

	var st unix.Stat_t
	for b.Loop() {
		dir := nextBenchDir("churn")
		regs := benchRegistrations(dir, blobs)
		for _, res := range m.VFS.RegisterFiles(ctx, regs) {
			if res.Err != nil {
				b.Fatalf("RegisterFiles %s: %v", res.Reg.Path, res.Err)
			}
		}
		for _, reg := range regs {
			if err := unix.Lstat(filepath.Join(m.MountDir, reg.Path), &st); err != nil {
				b.Fatalf("Lstat %s: %v", reg.Path, err)
			}
		}
		if err := os.RemoveAll(filepath.Join(m.MountDir, dir)); err != nil {
			b.Fatalf("RemoveAll: %v", err)
		}
	}
	b.ReportMetric(benchBatch, "files/op")
}

// BenchmarkXattrDigest measures the google.digest.sha256 xattr siso reads
// per output: served from the registration for virtual files, computed (and
// cached per node) for upper files.
func BenchmarkXattrDigest(b *testing.B) {
	for _, layer := range []string{"registered", "upper"} {
		b.Run(layer, func(b *testing.B) {
			m := vfstest.Mount(b, vfstest.Options{MockCAS: true})
			blobs := seedMockBlobs(b, m.MockDir, benchBlobSize)
			ctx := b.Context()

			dir := nextBenchDir("xattr")
			regs := benchRegistrations(dir, blobs)
			if layer == "registered" {
				for _, res := range m.VFS.RegisterFiles(ctx, regs) {
					if res.Err != nil {
						b.Fatalf("RegisterFiles %s: %v", res.Reg.Path, res.Err)
					}
				}
			} else {
				if err := os.MkdirAll(filepath.Join(m.MountDir, dir), 0755); err != nil {
					b.Fatalf("MkdirAll: %v", err)
				}
				content := make([]byte, benchBlobSize)
				for _, reg := range regs {
					if err := os.WriteFile(filepath.Join(m.MountDir, reg.Path), content, 0644); err != nil {
						b.Fatalf("WriteFile: %v", err)
					}
				}
			}

			buf := make([]byte, 128)
			for b.Loop() {
				for _, reg := range regs {
					if _, err := unix.Getxattr(filepath.Join(m.MountDir, reg.Path), "google.digest.sha256", buf); err != nil {
						b.Fatalf("Getxattr %s: %v", reg.Path, err)
					}
				}
			}
			b.ReportMetric(benchBatch, "files/op")
		})
	}
}
