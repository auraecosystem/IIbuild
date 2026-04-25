// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	stdpath "path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	log "github.com/golang/glog"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/path"
	"go.chromium.org/build/siso/runtimex"
	"go.chromium.org/build/siso/sync/semaphore"
)

var cppScanSema = semaphore.New("cppscan", runtimex.NumCPU())

// fsview is a view of filesystem per scandeps process.
// It will reduce unnecessary contention to filesystem.
type fsview struct {
	fs            *filesystem
	workspaceRoot string
	inputDeps     map[string][]string

	// precomputed trees for this include dirs (framework, sysroots).
	precomputedTrees []path.Path

	// search path: i.e. -I
	searchPaths []path.Path

	// quote search path: i.e. -iquote
	quotePaths []path.Path

	// framework search path: i.e. -F
	frameworkPaths []path.Path

	// true:exist false:notExist noEntry:not-checked-yet
	dirs  map[path.Path]bool
	files map[path.Path]*scanResult

	// top entries exist in searchPaths
	// dir -> directory entries in the dir.
	topEnts map[path.Path]*sync.Map

	// dirIdxs caches the global-index uint32 for each dir we've
	// added. fsview.get does dirIdxs[dir] (one map lookup, ~10ns)
	// then fs.nameIdx.has(idx, top) (sync.Map.Load + atomic
	// bit-test, ~30ns) instead of the previous 950ns
	// topEnts[dir].Load(top). Idempotent population keyed on
	// presence in dirIdxs.
	dirIdxs map[path.Path]uint32

	// result
	visited map[path.Path]bool

	// reuse allocations for pathJoin.
	pathbuf bytes.Buffer
}

func (fv *fsview) reset(fs *filesystem, workspaceRoot string, inputDeps map[string][]string, precomputedTrees []path.Path) {
	fv.fs = fs
	fv.workspaceRoot = workspaceRoot
	fv.inputDeps = inputDeps
	fv.precomputedTrees = precomputedTrees
	fv.searchPaths = fv.searchPaths[:0]
	fv.quotePaths = fv.quotePaths[:0]
	fv.frameworkPaths = fv.frameworkPaths[:0]
	clear(fv.dirs)
	clear(fv.files)
	clear(fv.topEnts)
	clear(fv.dirIdxs)
	clear(fv.visited)
	fv.pathbuf.Reset()
}

type searchPathType int

const (
	noSearchPath searchPathType = iota
	includeSearchPath
	quoteSearchPath
	frameworkSearchPath
)

func (fv *fsview) addDir(ctx context.Context, dir path.Path, searchPath searchPathType) {
	if _, ok := fv.fs.headersDirs[string(dir)]; ok {
		// use precomputed subtree for this directory,
		// so no need to handle this dir.
		return
	}
	var sysinc path.Path
	for _, sysinc = range fv.precomputedTrees {
		if dir == sysinc || (
		// Avoid strings.HasPrefix(dir, sysinc+"/") to reduce allocation in string concat.
		len(dir) > len(sysinc) && dir[len(sysinc)] == '/' && dir[:len(sysinc)] == sysinc) {
			// use precomputed subtree (sysroot or framework)
			// for this directory, so no need to handle this dir.
			return
		}
	}
	switch searchPath {
	case noSearchPath:
	case includeSearchPath:
		// dir may be added to dir stack, but not in searchPaths yet?
		seen := slices.Contains(fv.searchPaths, dir)
		if !seen {
			fv.searchPaths = append(fv.searchPaths, dir)
			if log.V(1) {
				clog.Infof(ctx, "add dir:%d %s", len(fv.searchPaths), dir)
			}
		}
	case quoteSearchPath:
		seen := slices.Contains(fv.quotePaths, dir)
		if !seen {
			fv.quotePaths = append(fv.quotePaths, dir)
			if log.V(1) {
				clog.Infof(ctx, "add dir[quote]:%d %s", len(fv.quotePaths), dir)
			}
		}
	case frameworkSearchPath:
		seen := slices.Contains(fv.frameworkPaths, dir)
		if !seen {
			fv.frameworkPaths = append(fv.frameworkPaths, dir)
			if log.V(1) {
				clog.Infof(ctx, "add dir[framework]:%d %s", len(fv.frameworkPaths), dir)
			}
		}
	}
	if log.V(1) {
		clog.Infof(ctx, "add dir readdir %s", dir)
	}
	dents, symlinks, err := fv.fs.ReadDir(ctx, fv.workspaceRoot, dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			clog.Warningf(ctx, "failed in readdir %s: %v", dir, err)
		}
		return
	}
	// need to add the dir, and its symlinks.
	fv.markVisited(dir)
	for _, sl := range symlinks {
		fv.markVisited(path.FromClean(sl))
	}
	// First time we see dir in this fsview: cache the dirIdx the
	// global name index already assigned (ReadDir registered every
	// dirent there, and fs.update keeps the bits in sync as new
	// files are generated). dirIdxs[dir] is the per-fsview hot
	// cache keyed by the relative dir (the form scanner.find has
	// in ds), looking up to the global rooted index. No dents.Range
	// here: ReadDir + fs.update have already populated the index.
	if _, alreadyAdded := fv.dirIdxs[dir]; !alreadyAdded {
		fv.topEnts[dir] = dents
		fv.dirIdxs[dir] = fv.fs.nameIdx.dirIndex(path.JoinRoot(fv.workspaceRoot, dir))
	}
}

func (fv *fsview) get(ctx context.Context, dir path.Path, name string) (path.Path, *scanResult, error) {
	top := topElem(name)
	// don't check topEnt for framework headers
	// since it would not work well because framework headers
	// uses symlinks.
	if top != ".." && !strings.HasSuffix(string(dir), ".framework/Headers") {
		// Two-stage probe via the global inverted index:
		//   1. Per-fsview dirIdxs cache: was this dir added to THIS
		//      scanner? If not, it can't contain anything from this
		//      fsview's perspective. Returns ErrNotExist directly.
		//      Also avoids eagerly assigning a dirIndex via the
		//      global map (which would inflate the unique dir count
		//      and risk hitting the bitset cap).
		//   2. Global nameIdx.has: does this dir contain top?
		idx, ok := fv.dirIdxs[dir]
		if !ok {
			DefaultStats.IndexShortCircuit.Add(1)
			return "", nil, fs.ErrNotExist
		}
		if !fv.fs.nameIdx.has(idx, top) {
			DefaultStats.IndexShortCircuit.Add(1)
			return "", nil, fs.ErrNotExist
		}
	}
	return fv.getKnown(ctx, dir, name)
}

// getKnown is the file-system-work part of get. The caller has
// already confirmed via the inverted index that dir contains a
// top-level entry whose first segment matches name's first segment,
// or has decided not to probe the index (framework headers, abs
// paths). Splitting this out lets scanner.find hoist the sync.Map
// load that the index check needs out of its per-probe loop.
func (fv *fsview) getKnown(ctx context.Context, dir path.Path, name string) (path.Path, *scanResult, error) {
	getStart := time.Now()
	defer func() {
		DefaultStats.FsviewGetCalls.Add(1)
		DefaultStats.FsviewGetNanos.Add(int64(time.Since(getStart)))
	}()
	incpath := fv.pathJoin(dir, name)
	if log.V(1) {
		clog.Infof(ctx, "find path %s/%s -> %s", dir, name, incpath)
	}
	if !filepath.IsLocal(string(incpath)) {
		// out of exxecroot?
		if log.V(1) {
			clog.Infof(ctx, "find not local")
		}
		return "", nil, fs.ErrNotExist
	}
	if v, ok := fv.visited[incpath]; ok {
		if !v {
			if log.V(1) {
				clog.Infof(ctx, "find visited not found")
			}
			return "", nil, fs.ErrNotExist
		}
	}
	incpath = path.FromClean(fv.fs.pathIntern(string(incpath)))
	sr, err := fv.scanFile(ctx, incpath)
	if log.V(1) {
		clog.Infof(ctx, "scanFile %q %v: %v", incpath, sr, err)
	}
	if err != nil {
		fv.visited[incpath] = false
		return "", nil, err
	}
	fv.markVisited(incpath)
	for _, sl := range sr.symlinkTargets {
		fv.markVisited(path.FromClean(sl))
	}
	return incpath, sr, err
}

func (fv *fsview) scanFile(ctx context.Context, fname path.Path) (*scanResult, error) {
	scanStart := time.Now()
	defer func() {
		DefaultStats.ScanFileCalls.Add(1)
		DefaultStats.ScanFileNanos.Add(int64(time.Since(scanStart)))
	}()
	sr, err := fv.scanResult(ctx, fname)
	if err != nil {
		return sr, err
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if sr.done {
		DefaultStats.FsviewHits.Add(1)
		return sr, sr.err
	}
	DefaultStats.FsviewMisses.Add(1)
	ctx, span := trace.NewSpan(ctx, "scanFile")
	defer span.Close(nil)

	readStart := time.Now()
	buf, visited, err := fv.fs.readFile(ctx, fv.workspaceRoot, fname)
	DefaultStats.ReadFileCalls.Add(1)
	DefaultStats.ReadFileNanos.Add(int64(time.Since(readStart)))
	if log.V(1) {
		clog.Infof(ctx, "scanFile readfile: %s %s %v", fname, visited, err)
	}
	if err != nil {
		return sr, sr.err
	}
	var includes []string
	var defines map[string][]string
	semaWaitStart := time.Now()
	err = cppScanSema.Do(ctx, func(ctx context.Context) error {
		DefaultStats.CPPScanSemaWaitNanos.Add(int64(time.Since(semaWaitStart)))
		scanInner := time.Now()
		var err error
		includes, defines, err = CPPScan(ctx, string(fname), buf)
		DefaultStats.CPPScanCalls.Add(1)
		DefaultStats.CPPScanNanos.Add(int64(time.Since(scanInner)))
		return err
	})
	sr.err = err
	sr.includes = make([]string, 0, len(includes))
	for _, incname := range includes {
		sr.includes = append(sr.includes, fv.fs.intern(incname))
	}
	sr.defines = make(map[string][]string, len(defines))
	for k, v := range defines {
		k := fv.fs.intern(k)
		values := make([]string, 0, len(v))
		for _, val := range v {
			values = append(values, fv.fs.intern(val))
		}
		sr.defines[k] = values
	}
	sr.symlinkTargets = visited
	sr.done = true
	return sr, sr.err
}

func (fv *fsview) scanResult(ctx context.Context, incpath path.Path) (*scanResult, error) {
	sr, ok := fv.getFile(incpath)
	if ok {
		if log.V(1) {
			clog.Infof(ctx, "scanResult getFile %q %v", incpath, sr)
		}
		if sr == nil {
			return nil, fs.ErrNotExist
		}
		return sr, nil
	}
	if strings.Contains(string(incpath), ".framework/Headers/") {
		// framework headers are symlinks to the framework bundle.
		// so we don't need to check the directory existence.
		if log.V(1) {
			clog.Infof(ctx, "scanResult for framework %q", incpath)
		}
	} else {
		s := string(incpath)
		i := -1
		for {
			j := strings.IndexByte(s[i+1:], '/')
			if j < 0 {
				break
			}
			i += 1 + j
			dirname := path.FromClean(s[:i])
			exist, ok := fv.checkDir(dirname)
			if ok {
				if exist {
					continue
				}
				if log.V(1) {
					clog.Infof(ctx, "scanResult %q checkDir=%q not exist", incpath, dirname)
				}
				return nil, fs.ErrNotExist
			}
			fi, err := fv.fs.statFollowSymlink(ctx, fv.workspaceRoot, dirname)
			if err != nil {
				fv.setDir(dirname, false)
				if log.V(1) {
					clog.Infof(ctx, "scanResult %q stat dir=%q not exist", incpath, dirname)
				}
				return nil, fs.ErrNotExist
			}
			if !fi.IsDir() {
				fv.setDir(dirname, false)
				if log.V(1) {
					clog.Infof(ctx, "scanResult %q dir=%q mode=%s", incpath, dirname, fi.Mode())
				}
				return nil, fs.ErrNotExist
			}
			fv.setDir(dirname, true)
		}
	}
	fi, err := fv.fs.statFollowSymlink(ctx, fv.workspaceRoot, incpath)
	if log.V(1) {
		clog.Infof(ctx, "scanResult stat %q: %v", incpath, err)
	}
	if err != nil {
		fv.setFile(incpath, nil)
		return nil, fs.ErrNotExist
	}
	if log.V(1) {
		clog.Infof(ctx, "scanResult stat %q mode=%s", incpath, fi.Mode())
	}
	if fi.Mode().IsDir() {
		fv.setDir(incpath, true)
		fv.setFile(incpath, nil)
		return nil, fs.ErrInvalid
	}
	if !fi.Mode().IsRegular() {
		fv.setFile(incpath, nil)
		return nil, fs.ErrInvalid
	}
	sr = &scanResult{}
	// Adopt the winning pointer: another fv may have just stored its
	// own fresh *scanResult for the same path; scanFile then serialises
	// on the winner's mutex so the file is only read once.
	sr = fv.setFile(incpath, sr)
	if strings.Contains(string(incpath), ".framework/Headers/") {
		fv.setDir(incpath.Dir(), true)
	}
	return sr, nil
}

func (fv *fsview) checkDir(dname path.Path) (exist, ok bool) {
	exist, ok = fv.dirs[dname]
	if ok {
		return exist, ok
	}
	exist, ok = fv.fs.getDir(fv.workspaceRoot, dname)
	if ok {
		fv.dirs[dname] = exist
		return exist, true
	}
	return false, false
}

func (fv *fsview) setDir(dname path.Path, exist bool) {
	fv.dirs[dname] = exist
	fv.fs.setDir(fv.workspaceRoot, dname, exist)
}

func (fv *fsview) getFile(fname path.Path) (*scanResult, bool) {
	sr, ok := fv.files[fname]
	if ok {
		return sr, ok
	}
	sr, ok = fv.fs.getFile(fv.workspaceRoot, fname)
	if !ok {
		return nil, false
	}
	fv.files[fname] = sr
	return sr, true
}

// setFile caches sr for fname, returning the winning shared *scanResult.
// When two goroutines race to insert a fresh &scanResult{} for the same
// path, only one stores; the other adopts the stored value via the
// return so scanFile serialises on a single mutex and reads the file
// once across the whole process. Callers MUST use the returned value.
func (fv *fsview) setFile(fname path.Path, sr *scanResult) *scanResult {
	actual := fv.fs.setFile(fv.workspaceRoot, fname, sr)
	fv.files[fname] = actual
	return actual
}

func (fv *fsview) markVisited(visits ...path.Path) {
	// First pass: walk the input list directly without cloning it.
	// Only spill into a pending stack when a visited node has
	// further dependencies in inputDeps to chase. Most files have
	// no inputDeps entry, so most calls allocate nothing.
	var pending []path.Path
	for _, v := range visits {
		if fv.visited[v] {
			continue
		}
		fv.visited[v] = true
		if deps := fv.inputDeps[string(v)]; len(deps) > 0 {
			for _, dep := range deps {
				pending = append(pending, path.FromClean(dep))
			}
		}
	}
	for len(pending) > 0 {
		n := len(pending) - 1
		v := pending[n]
		pending = pending[:n]
		if fv.visited[v] {
			continue
		}
		fv.visited[v] = true
		if deps := fv.inputDeps[string(v)]; len(deps) > 0 {
			for _, dep := range deps {
				pending = append(pending, path.FromClean(dep))
			}
		}
	}
}

func (fv *fsview) results() []path.Path {
	results := make([]path.Path, 0, len(fv.visited))
	for k, v := range fv.visited {
		if k == "" {
			continue
		}
		if strings.Contains(string(k), ":") {
			continue
		}
		if !v {
			continue
		}
		results = append(results, k)
	}
	sort.Slice(results, func(i, j int) bool { return results[i] < results[j] })
	return results
}

func topElem(name string) string {
	name = strings.TrimPrefix(name, "./")
	i := strings.IndexByte(name, '/')
	if i > 0 {
		return name[:i]
	}
	return name
}

func (fv *fsview) pathJoin(dir path.Path, fname string) path.Path {
	fv.pathbuf.Reset()
	if dir == "" || dir == "." {
		return path.FromClean(fname)
	}
	if strings.HasPrefix(fname, ".") {
		// e.g. "./foo.h", "../foo/bar.h"
		return path.Path(stdpath.Join(string(dir), fname))
	}
	// no path.Clean
	fv.pathbuf.WriteString(string(dir))
	fv.pathbuf.WriteByte('/')
	fv.pathbuf.WriteString(fname)
	return path.FromClean(fv.pathbuf.String())
}

// getHmap returns hmap excluding files that aren't under workspaceRoot.
func (fv *fsview) getHmap(ctx context.Context, hmap path.Path) (map[string]string, bool) {
	m, ok := fv.fs.getHmap(ctx, fv.workspaceRoot, hmap)
	mm := make(map[string]string)
	for k, v := range m {
		if filepath.IsAbs(v) {
			rel, err := filepath.Rel(fv.workspaceRoot, v)
			if err != nil || !filepath.IsLocal(rel) {
				clog.Warningf(ctx, "unacceptable dir for %s in hmap %s: %s: %v", k, hmap, v, err)
				continue
			}
			v = rel
		}
		mm[k] = v
	}
	return mm, ok
}
