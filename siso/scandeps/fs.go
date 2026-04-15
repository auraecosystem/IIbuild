// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"context"
	"fmt"
	"hash/maphash"
	"strings"
	"sync"
	"sync/atomic"

	log "github.com/golang/glog"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/hashfs/osfs"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/path"
)

// filesystem is mirror of hashfs to optimize for scandeps access pattern.
// it is shared for all scandeps processes.
// without this, hashfs would have lots of negative caches for non-existing
// header files for every include directory.
type filesystem struct {
	hashfs *hashfs.HashFS

	// shard by basename to reduce lock contention
	dirs  sync.Map // basename -> dir -> []dirents
	files sync.Map // basename -> files -> *scanresult

	dircache sync.Map // dir -> base -> bool

	hmaps sync.Map // hmap path -> *hmapresult

	// shard by maphash to reduce lock contention. typed
	// map[string]string + RWMutex per shard; the previous sync.Map
	// boxed string keys into interface{} on every access (~104M
	// allocations per chrome cache-cold build, top of the alloc
	// profile).
	symtab  [256]internShard  // for incname, macros
	pathtab [4096]internShard // for pathname
	seed    maphash.Seed

	// headersDirs is the set of directories that have a ":headers"
	// entry in InputDeps. addDir checks this once per call instead
	// of constructing dir+":headers" and looking up the InputDeps
	// map (which allocated ~17M strings per chrome cache-cold
	// build, the largest non-runtime alloc in fsview.addDir).
	// Read-only after ScanDeps.New, so safe to read without lock.
	headersDirs map[string]struct{}

	// debug-only counters for the read profile. Removed when the
	// scandeps mmap / persistent-cache work is settled.
	scanFileTotal  atomic.Int64 // entries to fsview.scanFile
	scanFileHit    atomic.Int64 // sr.done == true on entry to scanFile
	readFileTotal  atomic.Int64 // entries to filesystem.readFile
	readFileMmap   atomic.Int64 // readFile served via mmap fast path
	hmapReadTotal  atomic.Int64 // hmap-path reads via hashfs.ReadFile
	cacheEvictions atomic.Int64 // forgetFile invocations
	dirLockHolds   atomic.Int64 // count of per-directory read mutex acquires
}

type dircache struct {
	ready          chan struct{}
	m              sync.Map
	symlinkTargets []string
	err            error
}

// update updates filesystem modification by fi.
func (fsys *filesystem) update(ctx context.Context, fi *hashfs.FileInfo) {
	if log.V(1) {
		clog.Infof(ctx, "update %s dir:%t", fi.Path(), fi.IsDir())
	}
	var dname path.Path
	var base string
	if !fi.IsDir() {
		fname := fi.Path()
		fsys.forgetFile(fname)
		base = string(fname.Base())
		dname = fname.Dir()
	} else {
		dname = fi.Path()
	}
	// fix dircache
	for dname := dname; !strings.HasSuffix(string(dname), "/"); {
		v, ok := fsys.dircache.Load(dname)
		if !ok {
			base = string(dname.Base())
			dname = dname.Dir()
			continue
		}
		dc := v.(*dircache)
		select {
		case <-dc.ready:
		default:
			clog.Infof(ctx, "update race ReadDir&update %s", fi.Path())
			fsys.dircache.Delete(dname)
			base = string(dname.Base())
			dname = dname.Dir()
			continue
		}
		if dc.err != nil {
			// negative cache?
			clog.Infof(ctx, "update clear negative cache %s %v", fi.Path(), dc.err)
			fsys.dircache.Delete(dname)
			base = string(dname.Base())
			dname = dname.Dir()
			continue
		}
		if base != "" {
			dc.m.LoadOrStore(base, true)
		}
		base = string(dname.Base())
		dname = dname.Dir()
	}
	for !strings.HasSuffix(string(dname), "/") {
		if fsys.markDirExists(dname) {
			return
		}
		dname = dname.Dir()
	}
}

func (fsys *filesystem) forgetFile(fname path.Path) {
	fsys.cacheEvictions.Add(1)
	base := string(fname.Base())
	v, ok := fsys.files.Load(base)
	if ok {
		m := v.(*sync.Map)
		m.Delete(fname)
	}
}

func (fsys *filesystem) markDirExists(dname path.Path) bool {
	v, _ := fsys.dirs.LoadOrStore(string(dname.Base()), new(sync.Map))
	m := v.(*sync.Map)
	v, ok := m.Load(dname)
	if !ok {
		m.Store(dname, true)
		return false
	}
	exist := v.(bool)
	if exist {
		return true
	}
	m.Store(dname, true)
	return false
}

func (fsys *filesystem) ReadDir(ctx context.Context, workspaceRoot string, dname path.Path) (*sync.Map, []string, error) {
	fullpath := path.JoinRoot(workspaceRoot, dname)

	// To avoid allocation of `dircache` in LoadOrStore, call Load first here.
	dv, loaded := fsys.dircache.Load(fullpath)
	if !loaded {
		dv, loaded = fsys.dircache.LoadOrStore(fullpath, &dircache{
			ready: make(chan struct{}),
		})
	}

	dc := dv.(*dircache)
	if !loaded {
		go func() {
			if log.V(1) {
				clog.Infof(ctx, "fsys readdir %s", dname)
			}
			var dents []hashfs.DirEntry
			var visited []string
			var err error
			hfsys := fsys.hashfs.FileSystem(ctx, workspaceRoot)
			fi, err := hfsys.Stat(string(dname))
			if err == nil {
				if len(hfsys.Visited(fi)) > 1 {
					visited = hfsys.ExpandSymlinks(string(dname))
				}
				des, err := hfsys.ReadDir(string(dname))
				if err == nil {
					dents = make([]hashfs.DirEntry, 0, len(des))
					for _, de := range des {
						dents = append(dents, de.(hashfs.DirEntry))
					}
				}
			}
			dc.err = err
			dc.symlinkTargets = visited
			for _, de := range dents {
				if log.V(1) {
					clog.Infof(ctx, "dirent %q %q", fullpath, de.Name())
				}
				dc.m.Store(fsys.pathIntern(de.Name()), true)
			}
			walkName := fullpath
			for !strings.HasSuffix(string(walkName), "/") {
				if fsys.markDirExists(walkName) {
					break
				}
				walkName = walkName.Dir()
			}
			close(dc.ready)
		}()
	}
	select {
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("readdirnames[wait]: %w", context.Cause(ctx))
	case <-dc.ready:
	}
	if dc.err != nil {
		return nil, dc.symlinkTargets, dc.err
	}
	return &dc.m, dc.symlinkTargets, nil
}

// internShard is one shard of a typed string interning table. Replaces
// sync.Map for the hot scandeps intern paths, eliminating the
// interface-boxing allocation that sync.Map.Load pays per call.
type internShard struct {
	mu sync.RWMutex
	m  map[string]string
}

// get returns the canonical interned string for v, cloning v before
// storing if not already present. clone=false skips the Clone for
// callers that pass a stable Go string (path names from
// filepath.Base/Dir etc.).
func (s *internShard) get(v string, clone bool) string {
	s.mu.RLock()
	if existing, ok := s.m[v]; ok {
		s.mu.RUnlock()
		return existing
	}
	s.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.m[v]; ok {
		return existing
	}
	if s.m == nil {
		s.m = make(map[string]string)
	}
	if clone {
		v = strings.Clone(v)
	}
	s.m[v] = v
	return v
}

func (fsys *filesystem) intern(v string) string {
	i := int(maphash.String(fsys.seed, v) % uint64(len(fsys.symtab)))
	return fsys.symtab[i].get(v, true)
}

func (fsys *filesystem) pathIntern(v string) string {
	i := int(maphash.String(fsys.seed, v) % uint64(len(fsys.pathtab)))
	return fsys.pathtab[i].get(v, false)
}

func (fsys *filesystem) getDir(workspaceRoot string, dname path.Path) (exist, ok bool) {
	base := string(dname.Base())
	v, _ := fsys.dirs.LoadOrStore(base, new(sync.Map))
	m := v.(*sync.Map)
	v, ok = m.Load(path.JoinRoot(workspaceRoot, dname))
	if !ok {
		return false, false
	}
	exist = v.(bool)
	return exist, true
}

func (fsys *filesystem) setDir(workspaceRoot string, dname path.Path, exist bool) {
	v, _ := fsys.dirs.LoadOrStore(string(dname.Base()), new(sync.Map))
	m := v.(*sync.Map)
	m.Store(path.JoinRoot(workspaceRoot, dname), exist)
}

func (fsys *filesystem) getFile(workspaceRoot string, fname path.Path) (*scanResult, bool) {
	v, ok := fsys.files.Load(string(fname.Base()))
	if !ok {
		return nil, false
	}
	m := v.(*sync.Map)
	v, ok = m.Load(path.JoinRoot(workspaceRoot, fname))
	if !ok {
		return nil, false
	}
	sr := v.(*scanResult)
	return sr, true
}

// setFile stores sr as the cached scan result for fname and returns the
// actual stored value. Concurrent callers racing to store a freshly
// allocated *scanResult end up sharing the winner: callers should adopt
// the returned value and discard their local allocation. This also
// guarantees scanFile's mutex serialises the actual file read across
// goroutines (prior plain Store left each caller with its own *scanResult
// and caused parallel reads of the same path).
func (fsys *filesystem) setFile(workspaceRoot string, fname path.Path, sr *scanResult) *scanResult {
	v, _ := fsys.files.LoadOrStore(string(fname.Base()), new(sync.Map))
	m := v.(*sync.Map)
	actual, _ := m.LoadOrStore(path.JoinRoot(workspaceRoot, fname), sr)
	return actual.(*scanResult)
}

type hmapresult struct {
	mu sync.Mutex
	// done indicates if it has already been computed or not.
	done bool
	// ok indicates if the hmap was successfully parsed or not.
	ok bool
	// hmap entries: include -> file path.
	m map[string]string
}

// getHmap returns hmap and success flag.
// If the same hamp has been computed, the results are returned from cache.
func (fsys *filesystem) getHmap(ctx context.Context, workspaceRoot string, fname path.Path) (map[string]string, bool) {
	clog.Infof(ctx, "check hmap %s", fname)
	v, _ := fsys.hmaps.LoadOrStore(path.JoinRoot(workspaceRoot, fname), new(hmapresult))
	hr := v.(*hmapresult)
	hr.mu.Lock()
	defer hr.mu.Unlock()
	defer func() { hr.done = true }()
	if hr.done {
		clog.Infof(ctx, "check hmap %s: reuse ok=%t", fname, hr.ok)
		return hr.m, hr.ok
	}
	fsys.hmapReadTotal.Add(1)
	buf, err := fsys.hashfs.ReadFile(ctx, workspaceRoot, fname)
	if err != nil {
		clog.Warningf(ctx, "missing hmap %s: %v", fname, err)
		return nil, false
	}
	m, err := ParseHeaderMap(ctx, buf)
	if err != nil {
		clog.Warningf(ctx, "failed to parse hmap %s: %v", fname, err)
		return nil, false
	}
	clog.Infof(ctx, "hmap %s %d => %v", fname, len(buf), m)
	hr.m = m
	hr.ok = true
	return hr.m, hr.ok
}

// mmapScanThreshold is the file size above which readFile mmap's the
// header instead of allocating a fresh heap buffer. Set to 0 so every
// non-empty header takes the mmap path; the macOS per-vnode read
// serialization the mmap sidesteps applies regardless of file size,
// and the extra mmap+munmap syscalls per small file are noise on Linux.
// MmapPath itself guards size <= 0 and returns an error so empty files
// still go through the read fallback.
const mmapScanThreshold = 0

// readFile returns the bytes of root/fname, the symlink-resolved chain
// of paths that were followed, and an optional close function the caller
// MUST invoke after it has finished consuming the bytes. close is non-nil
// only when the bytes are mmap'd; nil close means the bytes are owned by
// the Go heap and need no release.
func (fsys *filesystem) readFile(ctx context.Context, root string, fname path.Path) ([]byte, []string, func(), error) {
	fsys.readFileTotal.Add(1)
	hfsys := fsys.hashfs.FileSystem(ctx, root)
	fi, err := hfsys.Stat(string(fname))
	if err != nil {
		return nil, nil, nil, err
	}
	var visited []string
	if len(hfsys.VisitedPaths(fi)) > 1 {
		visited = hfsys.ExpandSymlinks(string(fname))
	}
	// Per-directory read serialization. The same shared mutex is held by
	// the hashfs digester so concurrent scandeps + digester reads of the
	// same directory queue against each other.
	fullpath := string(path.JoinRoot(root, fname))
	dirMu := hashfs.AcquireFileDirReadMutex(fullpath)
	dirMu.Lock()
	fsys.dirLockHolds.Add(1)
	if hfi, ok := fi.(hashfs.FileInfo); ok && hfi.Size() >= mmapScanThreshold {
		if buf, closer, err := osfs.MmapPath(fullpath, hfi.Size()); err == nil {
			fsys.readFileMmap.Add(1)
			// Release the dir lock once the mapping exists; CPPScan reads
			// pages but the kernel-side serialization (if any) is tied to
			// the read syscall, not page faults on the mmap.
			dirMu.Unlock()
			// Populate the entry's digest from the mmap'd buffer so the
			// async hashfs digester sees e.d set and short-circuits its
			// own read of this header. Without this, the digester would
			// re-read every scandeps-mmap'd file (the inline-digest path
			// in HashFS.ReadFile no longer runs because we bypassed it).
			fsys.hashfs.SetInlineDigest(ctx, root, fname, buf)
			return buf, visited, func() { _ = closer() }, nil
		}
		// mmap failed; fall through to the read path under the same dir lock.
	}
	buf, err := hfsys.ReadFile(string(fname))
	dirMu.Unlock()
	if err != nil {
		return nil, nil, nil, err
	}
	return buf, visited, nil, nil
}

func (fsys *filesystem) statFollowSymlink(ctx context.Context, root string, fname path.Path) (hashfs.FileInfo, error) {
	hfsys := fsys.hashfs.FileSystem(ctx, root)
	fi, err := hfsys.Stat(string(fname))
	if err != nil {
		return hashfs.FileInfo{}, err
	}
	return fi.(hashfs.FileInfo), err
}
