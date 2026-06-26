// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package hashfs provides a filesystem with digest hash.
package hashfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	log "github.com/golang/glog"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/hashfs/osfs"
	pb "go.chromium.org/build/siso/hashfs/proto"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
	"go.chromium.org/build/siso/sync/semaphore"
	"go.chromium.org/build/siso/toolsupport/cartfsutil"
)

// Linux imposes a limit of at most 40 symlinks in any one path lookup.
// see: https://lwn.net/Articles/650786/
const maxSymlinks = 40

// ForgetMissingsSemaphore is a semaphore to control concurrent ForgetMissings.
// os.Lstat in ForgetMissings would create lots of thread. b/325565625
var ForgetMissingsSemaphore = semaphore.New("fs-forget", runtime.GOMAXPROCS(0)*2)

// FlushSemaphore is a semaphore to control concurrent flushes.
var FlushSemaphore = semaphore.New("fs-flush", max(runtime.GOMAXPROCS(0)*8, 200))

func isExecutable(fi fs.FileInfo, fname string, m map[string]bool) bool {
	if fi.Mode()&0111 != 0 {
		return true
	}
	return m[fname]
}

// NotifyFunc is the type of the function to notify the filesystem changes.
type NotifyFunc func(context.Context, *FileInfo)

// HashFS is a filesystem for digest hash.
type HashFS struct {
	opt       Option
	directory *directory

	notifies []NotifyFunc

	// OS wraps of OS I/O operations in the HashFS.
	OS           *osfs.OSFS
	singleflight singleflight.Group

	digester digester

	// loadErr keeps load error.
	loadErr error

	// clean if loaded state is matched with local disk's state.
	clean atomic.Bool

	// buildTargets is build targets stored in state file.
	// nil vs []string{} differs.
	// nil is not set (last build failed).
	// []string{} is set (last build succeeded without explicit target requested).
	buildTargets []string

	// loaded if state is loaded.
	loaded atomic.Bool

	// holds generated files (full path) in previous builds.
	previouslyGeneratedFiles []GeneratedFile

	// holds tainted files
	taintedFiles []string

	executables map[string]bool

	// writer for updated entries journal.
	journal journalWriter

	// trigger for SetState background goroutine finish.
	setStateCh chan error

	// records missing outputs to make hashfs non-clean when missing
	// outputs exists, so trigger rebuilds b/374179435
	missingOutputs sync.Map

	// dirInputCache memoizes expandDirInputs results within a build, keyed by
	// the directory's full path -> []string of its files.
	dirInputCache sync.Map
	// dirInputCached gates invalidation so builds with no directory inputs pay
	// only an atomic load.
	dirInputCached atomic.Bool

	// dirMtimeCache memoizes a directory target's effective mtime (the max
	// ModTime over its subtree) within a build, keyed by the directory's full
	// path -> *dirMtimeBox. A directory's own mtime does not move when a deep
	// descendant changes, so the subtree max is what up-to-date checks need.
	// The box carries a generation bumped by invalidateDirCaches, so a walk that
	// raced an overlapping mutation is rejected on the next read instead of
	// pinning a stale (too-low) mtime that would under-build the consumer.
	dirMtimeCache sync.Map
	// dirMtimeCached gates invalidation so builds with no directory targets pay
	// only an atomic load.
	dirMtimeCached atomic.Bool
}

// dirMtimeBox holds the cached effective mtime for one directory plus a
// generation counter. invalidateDirCaches bumps gen for every box whose
// directory overlaps a mutated path; a snapshot stamped with an older gen is
// stale and re-walked. The box (and its gen) outlive individual snapshots, so an
// invalidation that races a not-yet-stored walk still takes effect on the box.
type dirMtimeBox struct {
	gen  atomic.Uint64
	snap atomic.Pointer[dirMtimeSnap]
}

// dirMtimeSnap is a walk result stamped with the generation observed before the
// walk started.
type dirMtimeSnap struct {
	gen   uint64
	mtime time.Time
}

// dirMtimeAfterWalkHook, when non-nil, is called between the subtree walk and
// the snapshot store in DirEffectiveMtime. Tests set it to deterministically
// inject an overlapping mutation+invalidation into that window.
var dirMtimeAfterWalkHook func(cacheKey string)

// New creates a HashFS.
func New(ctx context.Context, opt Option) (*HashFS, error) {
	defer trace.Begin(ctx, "hashfs.New").End()
	if opt.OutputLocal == nil {
		opt.OutputLocal = func(context.Context, string) bool { return false }
	}
	if opt.Ignore == nil {
		opt.Ignore = func(context.Context, string) bool { return false }
	}
	if opt.DataSource == nil {
		opt.DataSource = noDataSource{}
	}
	opt.OSFSOption.OnCog = opt.CogFS != nil
	opt.OSFSOption.CartFS = opt.CartFS
	fsys := &HashFS{
		opt:       opt,
		directory: &directory{isRoot: true},
		OS:        osfs.New(ctx, "fs", opt.OSFSOption),

		digester: digester{
			quitEarly: opt.DeferDigest,
			q:         make(chan digestReq, 1000),
			quit:      make(chan struct{}),
			done:      make(chan struct{}),
		},
	}
	if opt.StateFile != "" {
		start := time.Now()
		journalFile := opt.StateFile + ".journal"

		fstate, err := Load(ctx, opt)
		if errors.Is(err, fs.ErrNotExist) {
			clog.Infof(ctx, "missing fs state. new build? %v", err)
			// missing .siso_fs_state is not considered as load error.
			fstate = &pb.State{}
		} else if err != nil {
			clog.Warningf(ctx, "Failed to load fs state from %s: %v", opt.StateFile, err)
			fsys.loadErr = err
			fstate = &pb.State{}
		} else {
			clog.Infof(ctx, "Load fs state from %s: %s", opt.StateFile, time.Since(start))
		}

		// Recover last build updates from the journal if the previous
		// build didn't finish properly (journal file not removed).
		// Skip the journal when state was corrupted, since we don't
		// have a valid base state to apply it to.
		var reconciled bool
		if fsys.loadErr == nil {
			reconciled = loadJournal(ctx, journalFile, fstate)
		}
		if err := fsys.SetState(ctx, fstate); err != nil {
			return nil, err
		}
		if reconciled {
			// Save fstate to make it base state for next journaling.
			err := Save(ctx, fstate, opt)
			if err != nil {
				clog.Errorf(ctx, "Failed to save reconciled fs state in %s: %v", opt.StateFile, err)
			}
		}
		err = os.Remove(journalFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			clog.Warningf(ctx, "Failed to remove journal: %v", err)
		}

		f, err := os.Create(journalFile)
		if err != nil {
			clog.Warningf(ctx, "Failed to create fs state journal: %v", err)
		} else {
			fsys.journal.w = f
		}
	}
	go fsys.digester.start(ctx)
	return fsys, nil
}

// LoadErr returns load error.
func (hfs *HashFS) LoadErr() error {
	return hfs.loadErr
}

// WaitReady waits fs state is updated in memory.
func (hfs *HashFS) WaitReady(ctx context.Context) error {
	if hfs.setStateCh == nil {
		return nil
	}
	defer trace.Begin(ctx, "hashfs.WaitReady").End()
	started := time.Now()
	select {
	case <-ctx.Done():
		clog.Warningf(ctx, "hashfs does not become ready %s: %v", time.Since(started), context.Cause(ctx))
		return context.Cause(ctx)

	case err := <-hfs.setStateCh:
		hfs.setStateCh = nil
		if err != nil {
			clog.Errorf(ctx, "hashfs does not become ready %s: %v", time.Since(started), err)
			return err
		}
		clog.Infof(ctx, "hashfs becomes ready: %v", time.Since(started))
	}
	return nil
}

// Notify causes the hashfs to relay filesystem motification to f.
func (hfs *HashFS) Notify(f NotifyFunc) {
	hfs.notifies = append(hfs.notifies, f)
}

// SetExecutables sets a map of full paths for files to be
// considered as executable, even if it is not executable on local disk.
func (hfs *HashFS) SetExecutables(ctx context.Context, m map[string]bool) {
	hfs.executables = m
	for fname := range m {
		e, _, _, ok := hfs.directory.lookup(ctx, fname)
		if ok {
			clog.Infof(ctx, "set executable bit on %q", fname)
			e.mode |= 0111
		}
	}
}

// SetBuildTargets sets build targets.
func (hfs *HashFS) SetBuildTargets(ctx context.Context, buildTargets []string, success bool) {
	if !success {
		hfs.buildTargets = nil
		clog.Infof(ctx, "set no build targets")
		return
	}
	hfs.buildTargets = make([]string, len(buildTargets))
	copy(hfs.buildTargets, buildTargets)
	clog.Infof(ctx, "set build targets=%q", hfs.buildTargets)
}

// shouldSkipSave reports whether the current state should not be
// persisted to disk. Each condition is a reason the in-memory state
// is unreliable or unchanged.
func (hfs *HashFS) shouldSkipSave() bool {
	// is .siso_fs_state doesn't exist, need to save.
	_, err := os.Stat(hfs.opt.StateFile)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	// State matches disk, nothing to write.
	if hfs.clean.Load() {
		return true
	}
	// State was never fully loaded, saving would lose data.
	if !hfs.loaded.Load() {
		return true
	}
	// Deferred-digest mode with no journal updates means no changes.
	if hfs.opt.DeferDigest && hfs.journal.n == 0 {
		return true
	}
	// Tainted files present: state may be corrupted.
	if len(hfs.taintedFiles) > 0 {
		return true
	}
	return false
}

// Close closes the HashFS.
// Persists current state in opt.StateFile.
func (hfs *HashFS) Close(ctx context.Context) error {
	clog.Infof(ctx, "fs close")
	hfs.digester.stop(ctx)
	if hfs.opt.StateFile == "" {
		return nil
	}
	err := hfs.journal.Close()
	if err != nil {
		clog.Warningf(ctx, "Failed to close journal %v", err)
	}
	clog.Infof(ctx, "close journal")
	if hfs.shouldSkipSave() {
		clog.Warningf(ctx, "not save state clean=%t loaded=%t journal:%d tainted:%d", hfs.clean.Load(), hfs.loaded.Load(), hfs.journal.n, len(hfs.taintedFiles))
		return nil
	}
	err = Save(ctx, hfs.State(ctx), hfs.opt)
	if err != nil {
		clog.Errorf(ctx, "Failed to save fs state in %s: %v", hfs.opt.StateFile, err)
		if rerr := os.Remove(hfs.opt.StateFile); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			clog.Errorf(ctx, "Failed to remove stale fs state %s: %v", hfs.opt.StateFile, err)
		}
		return err
	}
	clog.Infof(ctx, "Saved fs state in %s", hfs.opt.StateFile)
	return nil
}

// IsClean returns whether hashfs is clean for buildTargets (i.e. sync with local disk).
func (hfs *HashFS) IsClean(buildTargets []string) bool {
	if !hfs.clean.Load() {
		return false
	}
	// we distinguish nil vs []string{}.
	if hfs.buildTargets == nil {
		return false
	}
	return slices.Equal(hfs.buildTargets, buildTargets)
}

// GeneratedFile is a file generated by a previous build (path plus the cmdhash
// of the step that produced it). The cmdhash lets callers distinguish a
// directory output's own members (same cmdhash) from a foreign output that
// merely nests under it.
type GeneratedFile struct {
	Path    string
	CmdHash []byte
}

// PreviouslyGeneratedFiles returns the files generated (i.e. with a cmdhash) in
// the previous builds, each with its producing cmdhash.
// It will reset internal data, so next call will return nil.
func (hfs *HashFS) PreviouslyGeneratedFiles() []GeneratedFile {
	p := hfs.previouslyGeneratedFiles
	hfs.previouslyGeneratedFiles = nil
	return p
}

// TaintedFiles returns a list of manually modified generated files.
func (hfs *HashFS) TaintedFiles() []string {
	return hfs.taintedFiles
}

// AddMissingOutput adds a missing output.
func (hfs *HashFS) AddMissingOutput(ctx context.Context, root, fname string) {
	hfs.missingOutputs.Store(filepath.ToSlash(filepath.Join(root, fname)), true)
}

// FileSystem returns FileSystem interface at dir.
func (hfs *HashFS) FileSystem(ctx context.Context, dir string) FileSystem {
	return FileSystem{
		hashFS: hfs,
		ctx:    ctx,
		dir:    dir,
	}
}

// DataSource returns DataSource of the HashFS.
func (hfs *HashFS) DataSource() DataSource {
	return hfs.opt.DataSource
}

// OnCog returns whether it is on Cog or not.
func (hfs *HashFS) OnCog() bool {
	return hfs.opt.CogFS != nil
}

// OnCartFS returns whether it is on CartFS or not.
func (hfs *HashFS) OnCartFS() bool {
	return hfs.opt.CartFS != nil
}

func needPathClean(names ...string) bool {
	for _, name := range names {
		// even on windows, we use /-path in hashfs.
		if strings.Contains(name, `\`) {
			return true
		}
		if strings.Contains(name, "//") {
			return true
		}
		i := strings.IndexByte(name, '.')
		if i < 0 {
			continue
		}
		name = name[i:]
		if strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../") {
			return true
		}
	}
	return false
}

func makeFullpath(root, fname string) string {
	if filepath.IsAbs(fname) {
		return filepath.ToSlash(fname)
	}
	return filepath.ToSlash(filepath.Join(root, fname))
}

// OutputLocalKey returns the key NeedFlush hands the OutputLocal predicate: the
// absolute, slash-cleaned path with a directory target's trailing slash
// preserved, so a directory output is decided as a unit. The graph classifier
// pre-computes predicate keys through this same function, so its stored keys and
// NeedFlush's lookups cannot drift (the trailing slash must be on both or
// neither).
func OutputLocalKey(root, fname string) string {
	full := makeFullpath(root, fname)
	if strings.HasSuffix(fname, "/") && !strings.HasSuffix(full, "/") {
		// makeFullpath (filepath.Join) drops the trailing slash; restore the
		// directory marker so OutputLocal sees the same form the classifier keyed.
		full += "/"
	}
	return full
}

func (hfs *HashFS) dirLookup(ctx context.Context, root, fname string) (*entry, string, *directory, bool) {
	if filepath.IsAbs(fname) {
		return hfs.directory.lookup(ctx, filepath.ToSlash(fname))
	}
	if needPathClean(root, fname) {
		return hfs.directory.lookup(ctx, filepath.ToSlash(filepath.Join(root, fname)))
	}
	e, _, _, ok := hfs.directory.lookup(ctx, root)
	if !ok {
		return nil, fname, nil, false
	}
	if !e.isDirectory() {
		return nil, fname, nil, false
	}
	e, dir, resolved, ok := e.directory.lookupEntry(ctx, fname)
	if ok {
		return e, fname, dir, true
	}
	if resolved != "" {
		resolvedName := resolved
		if !filepath.IsAbs(resolved) {
			resolvedName = filepath.ToSlash(filepath.Join(root, resolved))
		}
		return hfs.directory.lookup(ctx, resolvedName)
	}
	return nil, fname, nil, false
}

// commitEntry persists a mutation: stores the entry in the directory
// tree, triggers digest computation, notifies observers, and journals.
func (hfs *HashFS) commitEntry(ctx context.Context, fname string, e *entry) error {
	ee, err := hfs.directory.store(ctx, fname, e)
	if err != nil {
		return err
	}
	hfs.digester.lazyCompute(ctx, fname, ee)
	for _, f := range hfs.notifies {
		f(ctx, &FileInfo{fname: fname, e: ee})
	}
	hfs.journalEntry(ctx, fname, ee)
	return nil
}

// getOrCreateEntry looks up fname in the directory tree, creating and
// storing a new local entry from disk if not found.
// Returns the entry and the resolved fname (symlinks in intermediate
// path components followed).
func (hfs *HashFS) getOrCreateEntry(ctx context.Context, fname string) (*entry, string, error) {
	e, fname, _, ok := hfs.directory.lookup(ctx, fname)
	if ok {
		e.mu.Lock()
		err := e.err
		e.mu.Unlock()
		if err != nil {
			return nil, fname, err
		}
		return e, fname, nil
	}
	e = newLocalEntry()
	e.init(ctx, fname, hfs.executables, hfs.OS)
	if errors.Is(e.err, context.Canceled) {
		return nil, fname, e.err
	}
	e, err := hfs.directory.store(ctx, fname, e)
	if err != nil {
		clog.Warningf(ctx, "failed to store %s %s: %v", fname, e, err)
		return nil, fname, err
	}
	if e.err != nil {
		return nil, fname, e.err
	}
	clog.Infof(ctx, "stat new entry %s %s", fname, e)
	return e, fname, nil
}

// statOpts controls optional behaviors of HashFS.stat.
type statOpts struct {
	needCompute         bool // queue a digest compute for a new entry
	skipDirMtimeRefresh bool // skip dir cache-hit mtime-refresh Lstat (StatIfExists)
}

// Stat returns a FileInfo at root/fname.
func (hfs *HashFS) Stat(ctx context.Context, root, fname string) (FileInfo, error) {
	return hfs.stat(ctx, root, fname, statOpts{needCompute: true})
}

// StatIfExists is like Stat but skips the dir cache-hit mtime-refresh Lstat.
// Use when only existence/type is needed, not a fresh mtime/size.
func (hfs *HashFS) StatIfExists(ctx context.Context, root, fname string) (FileInfo, error) {
	return hfs.stat(ctx, root, fname, statOpts{needCompute: true, skipDirMtimeRefresh: true})
}

// statTracer tracks the execution time of each step in HashFS.stat.
// It uses fixed-size arrays to avoid heap allocations in the fast path (when total time < 200ms),
// preventing regressions in allocation tests like TestStatAllocs.
type statTracer struct {
	start     time.Time
	stepStart time.Time
	names     [10]string
	durs      [10]time.Duration
	count     int
}

func (t *statTracer) record(name string) {
	if t.count < len(t.names) {
		t.names[t.count] = name
		t.durs[t.count] = time.Since(t.stepStart)
		t.count++
	}
	t.stepStart = time.Now()
}

// stat looks up or creates the hashfs entry for root/fname.
// See statOpts for the optional directory-Lstat short-circuits.
func (hfs *HashFS) stat(ctx context.Context, root, fname string, opts statOpts) (FileInfo, error) {
	var tracer statTracer
	tracer.start = time.Now()
	tracer.stepStart = tracer.start
	defer func(t *statTracer) {
		total := time.Since(t.start)
		if total > 200*time.Millisecond {
			var parts []string
			for i := range t.count {
				parts = append(parts, fmt.Sprintf("%s:%s", t.names[i], t.durs[i]))
			}
			clog.Infof(ctx, "stat slow %s/%s: total %s, steps: %s", root, fname, total, strings.Join(parts, ", "))
		}
	}(&tracer)

	if log.V(1) {
		clog.Infof(ctx, "stat @%s %s", root, fname)
	}
	// fast path
	e, fname, _, ok := hfs.dirLookup(ctx, root, fname)
	tracer.record("dirLookup")
	if log.V(1) {
		clog.Infof(ctx, "stat @%s -> %s", root, fname)
	}
	if ok {
		e, err := hfs.statHit(ctx, root, fname, e, opts, &tracer)
		if err != nil {
			return FileInfo{}, err
		}
		return FileInfo{root: root, fname: fname, e: e}, nil
	}
	// slow path
	fullname := makeFullpath(root, fname)
	for {
		ev, err, _ := hfs.singleflight.Do(fullname, func() (any, error) {
			return hfs.statNewEntry(ctx, root, fname, fullname, opts, &tracer)
		})
		if ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			// if singleflight one was canceled, but current ctx is still active, retry.
			clog.Warningf(ctx, "retry statNewEntry %q: %v", fullname, err)
			continue
		}
		if err != nil {
			return FileInfo{}, err
		}
		e = ev.(*entry)
		break
	}
	return FileInfo{root: root, fname: fname, e: e}, nil
}

func (hfs *HashFS) statHit(ctx context.Context, root, fname string, e *entry, opts statOpts, tracer *statTracer) (*entry, error) {
	e.mu.Lock()
	err := e.err
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if e.isDirectory() {
		if opts.skipDirMtimeRefresh {
			// Skip the refresh Lstat: existence-only caller (StatIfExists).
			return e, nil
		}
		// directory's mtime has been updated locally
		// where hashfs doesn't know. e.g. add new file
		// in the directory by local run.
		fullname := makeFullpath(root, fname)
		lfi, err := hfs.OS.Lstat(ctx, fullname)
		tracer.record("lstat")
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// A build-without-bytes directory output (recorded from an action,
			// not local) lives in CAS, not on disk, so report it present. A
			// directory with no action digest stays reported missing.
			e.mu.Lock()
			buildWithoutBytes := !e.local && len(e.cmdhash) > 0 && !e.action.IsZero()
			e.mu.Unlock()
			if buildWithoutBytes {
				return e, nil
			}
			// virtually created dir in hashfs, so no need to update mtime.
			clog.Infof(ctx, "stat hashfs dir %s. doesn't exist in local", fullname)
			return e, err
		case errors.Is(err, context.Canceled):
			// Context canceled is normal during shutdown
			// or when a racing goroutine loses; not
			// unexpected.
			return e, err
		case err != nil:
			clog.Warningf(ctx, "unexpected dir stat fail %s: %v", fullname, err)
			return e, err
		default:
			mtime := lfi.ModTime()
			// adjust for clock stepback by NTP
			err = waitUntilModTime(ctx, fullname, mtime)
			tracer.record("waitUntilModTime")
			if err != nil {
				return e, err
			}
			e.mu.Lock()
			e.mtime = mtime
			if e.updatedTime.Before(mtime) {
				// if no cmdhash, it may not be generated by any step, so keep updated_time with mtime silently.
				if len(e.cmdhash) > 0 {
					clog.Warningf(ctx, "unexpected update dir mtime %s %v; updated_time=%v", fullname, mtime, e.updatedTime)
				}
				e.updatedTime = mtime
			}
			e.mu.Unlock()
		}
	}
	return e, nil
}

func (hfs *HashFS) statNewEntry(ctx context.Context, root, fname, fullname string, opts statOpts, tracer *statTracer) (*entry, error) {
	// check again for racing singlefight statNewEntry.
	e, fname, dir, ok := hfs.dirLookup(ctx, root, fname)
	tracer.record("dirLookup")
	if log.V(1) {
		clog.Infof(ctx, "stat @%s -> %s", root, fname)
	}
	if ok {
		return hfs.statHit(ctx, root, fname, e, opts, tracer)
	}
	e = newLocalEntry()
	e.init(ctx, fullname, hfs.executables, hfs.OS)
	tracer.record("init")
	if log.V(1) {
		clog.Infof(ctx, "stat new entry %s %s", fullname, e)
	}
	if errors.Is(e.err, context.Canceled) {
		return e, e.err
	}
	var err error
	if dir != nil {
		e, err = dir.store(ctx, filepath.Base(fullname), e)
		if errors.Is(err, errRootSymlink) {
			e, err = hfs.directory.store(ctx, fullname, e)
		}
	} else {
		e, err = hfs.directory.store(ctx, fullname, e)
	}
	tracer.record("store")
	if err != nil {
		clog.Warningf(ctx, "failed to store %s %s in %s: %v", fullname, e, dir, err)
		return e, err
	}
	if e.err != nil {
		return e, e.err
	}
	if opts.needCompute {
		hfs.digester.lazyCompute(ctx, fullname, e)
		tracer.record("lazyCompute")
	}
	return e, nil
}

// SymlinkError is an error when reading symlink file.
type SymlinkError struct {
	Path   string
	Target string
}

func (e SymlinkError) Error() string {
	return fmt.Sprintf("reading symlink %q: target=%q", e.Path, e.Target)
}

// ReadDir returns directory entries of root/name.
func (hfs *HashFS) ReadDir(ctx context.Context, root, name string) (dents []DirEntry, err error) {
	ctx, span := trace.NewSpan(ctx, "read-dir")
	defer span.Close(nil)
	if log.V(1) {
		clog.Infof(ctx, "readdir @%s %s", root, name)
		defer func() {
			clog.Infof(ctx, "readdir @%s %s -> %d %v", root, name, len(dents), err)
		}()
	}
	dname := makeFullpath(root, name)
	e, dname, err := hfs.getOrCreateEntry(ctx, dname)
	if err != nil {
		return nil, fmt.Errorf("read dir %s: %w", dname, err)
	}
	if e.isSymlink() {
		relDname, err := filepath.Rel(root, dname)
		if err != nil || !filepath.IsLocal(relDname) {
			clog.Warningf(ctx, "read dir: symlink rel root %q: %v", dname, err)
			return nil, SymlinkError{Path: dname, Target: e.target}
		}
		return nil, SymlinkError{Path: relDname, Target: e.target}
	}
	if !e.isDirectory() {
		return nil, fmt.Errorf("read dir %s: not dir: %w", dname, os.ErrPermission)
	}
	// TODO(ukai): fix race in updateDir -> store.
	names := e.updateDir(ctx, hfs, dname)
	if log.V(1) {
		clog.Infof(ctx, "update-dir %s -> %d", dname, len(names))
	}
	var ents []DirEntry
	e.directory.m.Range(func(k, v any) bool {
		name := k.(string)
		ee := v.(*entry)
		if ee.err != nil {
			return true
		}
		ents = append(ents, DirEntry{
			fi: FileInfo{
				root:  root,
				fname: filepath.ToSlash(filepath.Join(dname, name)),
				e:     ee,
			},
		})
		return true
	})
	return ents, nil
}

// ReadFile reads a contents of root/fname.
func (hfs *HashFS) ReadFile(ctx context.Context, root, fname string) ([]byte, error) {
	ctx, span := trace.NewSpan(ctx, "read-file")
	defer span.Close(nil)
	if log.V(1) {
		clog.Infof(ctx, "readfile @%s %s", root, fname)
	}
	fname = makeFullpath(root, fname)
	span.SetAttr("fname", fname)
	e, fname, err := hfs.getOrCreateEntry(ctx, fname)
	if err != nil {
		return nil, fmt.Errorf("read file %s: %w", fname, err)
	}
	if len(e.buf) > 0 {
		return e.buf, nil
	}
	e.mu.RLock()
	ed := e.d
	e.mu.RUnlock()
	// If digest is known and the file is not flushed to disk, read from CAS.
	// Otherwise, read from local disk, which will also compute the digest if unknown.
	if !ed.IsZero() {
		// digest is known.
		lfi, err := hfs.OS.Lstat(ctx, fname)
		// check it is already flushed to disk or not.
		if err != nil || !e.getMtime().Equal(lfi.ModTime()) || ed.SizeBytes != lfi.Size() {
			// not yet flushed, read from CAS
			buf, err := digest.DataToBytes(ctx, digest.NewData(e.src, ed))
			if log.V(1) {
				clog.Infof(ctx, "readfile(%s) %s: %v", ed, fname, err)
			}
			return buf, err
		}
		// already flushed. reading from local disk is faster.
	}
	if e.isSymlink() {
		relFname, err := filepath.Rel(root, fname)
		if err != nil || !filepath.IsLocal(relFname) {
			clog.Warningf(ctx, "readfile: symlink rel root %q: %v", fname, err)
			return nil, SymlinkError{Path: fname, Target: e.target}
		}
		return nil, SymlinkError{Path: relFname, Target: e.target}
	}
	if e.src == nil {
		return nil, fmt.Errorf("readfile %s: no src", fname)
	}
	src := hfs.OS.FileSource(fname, -1)
	rd, err := src.Open(ctx)
	if err != nil {
		return nil, fmt.Errorf("readfile %s: %w", fname, err)
	}
	defer rd.Close()
	size := max(e.size, 0)
	buf := make([]byte, size)
	_, err = io.ReadFull(rd, buf)
	if log.V(1) {
		clog.Infof(ctx, "readfile(disk) %s: %v", fname, err)
	}
	// async compute digest.
	hfs.digester.lazyCompute(ctx, fname, e)
	return buf, err
}

// WriteFile writes a contents in root/fname with mtime and cmdhash, edgehash.
func (hfs *HashFS) WriteFile(ctx context.Context, root, fname string, b []byte, isExecutable bool, mtime time.Time, cmdhash, edgehash []byte) error {
	ctx, span := trace.NewSpan(ctx, "write-file")
	defer span.Close(nil)
	if log.V(1) {
		clog.Infof(ctx, "writefile @%s %s x:%t mtime:%s", root, fname, isExecutable, mtime)
	}
	hfs.clean.Store(false)
	data := digest.FromBytes(fname, b)
	fname = makeFullpath(root, fname)
	span.SetAttr("fname", fname)
	lready := make(chan bool, 1)
	lready <- true
	mode := fs.FileMode(0644)
	if isExecutable {
		mode |= 0111
	}
	e := &entry{
		lready:      lready,
		size:        data.Digest().SizeBytes,
		mtime:       mtime,
		mode:        mode,
		src:         data,
		d:           data.Digest(),
		buf:         b,
		cmdhash:     cmdhash,
		edgehash:    edgehash,
		updatedTime: time.Now(),
		isChanged:   true,
	}
	err := hfs.commitEntry(ctx, fname, e)
	if err == nil {
		hfs.invalidateDirCaches(fname)
	}
	clog.Infof(ctx, "writefile %s x:%t mtime:%s: %v", fname, isExecutable, mtime, err)
	return err
}

// Symlink creates a symlink to target at root/linkpath with mtime and cmdhash, edgehash.
func (hfs *HashFS) Symlink(ctx context.Context, root, target, linkpath string, mtime time.Time, cmdhash, edgehash []byte) error {
	if log.V(1) {
		clog.Infof(ctx, "symlink @%s %s -> %s", root, linkpath, target)
	}
	hfs.clean.Store(false)
	linkfname := makeFullpath(root, linkpath)
	lready := make(chan bool, 1)
	lready <- true
	e := &entry{
		lready:      lready,
		mtime:       mtime,
		mode:        0644 | fs.ModeSymlink,
		cmdhash:     cmdhash,
		edgehash:    edgehash,
		target:      target,
		updatedTime: time.Now(),
		isChanged:   true,
	}
	err := hfs.commitEntry(ctx, linkfname, e)
	if err == nil {
		hfs.invalidateDirCaches(linkfname)
	}
	clog.Infof(ctx, "symlink @%s %s -> %s: %v", root, linkpath, target, err)
	return err
}

// Copy copies a file from root/src to root/dst with mtime and cmdhash, edgehash.
// if src is dir, returns error.
func (hfs *HashFS) Copy(ctx context.Context, root, src, dst string, mtime time.Time, cmdhash, edgehash []byte) error {
	if log.V(1) {
		clog.Infof(ctx, "copy @%s %s to %s", root, src, dst)
	}
	hfs.clean.Store(false)
	srcfname := makeFullpath(root, src)
	dstfname := makeFullpath(root, dst)
	e, _, err := hfs.getOrCreateEntry(ctx, srcfname)
	if err != nil {
		return err
	}
	subdir := e.getDir()
	if subdir != nil {
		return fmt.Errorf("is a directory: %s", srcfname)
	}
	if lsrc, ok := e.src.(osfs.FileSource); ok {
		_, err := hfs.OS.Lstat(ctx, lsrc.Fname)
		if err != nil {
			// src file uses local file, but not available
			return fmt.Errorf("copy src: %w", err)
		}
	}
	if !e.isSymlink() {
		hfs.digester.compute(ctx, srcfname, e)
	}
	lready := make(chan bool, 1)
	lready <- true
	newEnt := &entry{
		lready:   lready,
		size:     e.size,
		mtime:    mtime,
		mode:     e.mode,
		cmdhash:  cmdhash,
		edgehash: edgehash,
		target:   e.target,
		// use the same data source as src if any.
		src:         e.src,
		d:           e.d,
		buf:         e.buf,
		updatedTime: time.Now(),
		isChanged:   true,
	}
	err = hfs.commitEntry(ctx, dstfname, newEnt)
	if err == nil {
		hfs.invalidateDirCaches(dstfname)
	}
	clog.Infof(ctx, "copy %s to %s: %v", srcfname, dstfname, err)
	return err
}

// Mkdir makes a directory at root/dirname.
func (hfs *HashFS) Mkdir(ctx context.Context, root, dirname string, cmdhash, edgehash []byte) error {
	if log.V(1) {
		clog.Infof(ctx, "mkdir @%s %s", root, dirname)
	}
	hfs.clean.Store(false)
	dirname = makeFullpath(root, dirname)
	fi, err := hfs.OS.Lstat(ctx, dirname)
	mtime := time.Now()
	if err == nil && fi.IsDir() {
		err := hfs.OS.Chtimes(ctx, dirname, time.Time{}, mtime)
		if err != nil {
			clog.Warningf(ctx, "failed to set dir mtime %s: %v: %v", dirname, mtime, err)
		}
	} else {
		err := hfs.OS.MkdirAll(ctx, dirname, 0755)
		if err != nil {
			return err
		}
		fi, err := hfs.OS.Lstat(ctx, dirname)
		if err != nil {
			return err
		}
		if mtime.Before(fi.ModTime()) {
			mtime = fi.ModTime()
		}
	}
	lready := make(chan bool, 1)
	lready <- true

	e := &entry{
		lready:      lready,
		mtime:       mtime,
		mode:        0644 | fs.ModeDir,
		cmdhash:     cmdhash,
		edgehash:    edgehash,
		directory:   &directory{},
		updatedTime: time.Now(),
		isChanged:   true,
	}
	ee, err := hfs.directory.store(ctx, dirname, e)
	if err == nil {
		hfs.digester.lazyCompute(ctx, dirname, ee)
		for _, f := range hfs.notifies {
			f(ctx, &FileInfo{fname: dirname, e: ee})
		}
	}
	if serr, ok := errors.AsType[storeRaceError](err); ok {
		curEntry, ok := serr.curEntry.(*entry)
		if ok {
			// Mkdir succeeds if cur entry is the directory and has the same cmdhash, or cur cmdhash exists but trying to add no cmdhash.
			if curEntry != nil && curEntry.getDir() != nil && (bytes.Equal(cmdhash, curEntry.cmdhash) || (len(curEntry.cmdhash) > 0 && len(cmdhash) == 0)) {
				err = nil
			}
		}
	}
	clog.Infof(ctx, "mkdir %s %s: %v", dirname, mtime, err)
	if err != nil {
		return err
	}
	hfs.invalidateDirCaches(dirname)
	if len(cmdhash) > 0 {
		hfs.journalEntry(ctx, dirname, e)
	}
	return nil
}

// Remove removes a file at root/fname.
func (hfs *HashFS) Remove(ctx context.Context, root, fname string) error {
	if log.V(1) {
		clog.Infof(ctx, "remove @%s %s", root, fname)
	}
	hfs.clean.Store(false)
	fname = makeFullpath(root, fname)
	lready := make(chan bool, 1)
	lready <- true
	e := &entry{
		lready: lready,
		err:    fs.ErrNotExist,
	}
	_, err := hfs.directory.store(ctx, fname, e)
	hfs.invalidateDirCaches(fname)
	clog.Infof(ctx, "remove %s: %v", fname, err)
	return err
}

// RemoveAll removes all files under root/name.
// Also removes from the disk at the same time.
func (hfs *HashFS) RemoveAll(ctx context.Context, root, name string) error {
	if log.V(1) {
		clog.Infof(ctx, "removeAll @%s %s", root, name)
	}
	hfs.clean.Store(false)
	name = makeFullpath(root, name)
	err := os.RemoveAll(name)
	if err == nil {
		err = fs.ErrNotExist
	}
	lready := make(chan bool, 1)
	lready <- true
	e := &entry{
		lready: lready,
		err:    err,
	}
	_, err = hfs.directory.store(ctx, name, e)
	hfs.invalidateDirCaches(name)
	e.mu.Lock()
	eErr := e.err
	e.mu.Unlock()
	clog.Infof(ctx, "removeAll %s [%v]: %v", name, eErr, err)
	return err
}

// ResetDirOutput removes a directory output (disk tree and recorded subtree)
// before its step runs, so a rerun with fewer files leaves no stale members.
// It does NOT recreate the dir: the action makes its own output directory (like
// a file output), matching the REAPI worker, which makes only the parent. The
// parent is ensured; contents are re-recorded from disk after the step runs.
func (hfs *HashFS) ResetDirOutput(ctx context.Context, root, name string) error {
	fullpath := makeFullpath(root, name)
	hfs.clean.Store(false)
	if err := os.RemoveAll(fullpath); err != nil {
		return err
	}
	// Drop the recorded subtree as a unit (owned by this step).
	hfs.directory.deleteForce(ctx, fullpath)
	hfs.invalidateDirCaches(fullpath)
	// Ensure the parent via the OSFS wrapper so the mkdir is counted in I/O
	// metrics, consistent with flushDir.
	if err := hfs.OS.MkdirAll(ctx, filepath.Dir(fullpath), 0755); err != nil {
		return err
	}
	return nil
}

// RemoveStaleDirMembers removes on-disk entries under the directory output dir
// that are absent from keep, the authoritative set of workspace-relative paths
// the new output tree contains (dir plus its members, from the action result).
// The remote/cache path records a fresh tree (ForgetOutputs + Update) and
// flushes it, but a flush only adds files; it never removes members the new tree
// dropped. So a directory output that shrank across builds, materialized
// locally, would keep the prior build's extra files on disk. Local execution
// avoids this with ResetDirOutput's pre-run wipe; this is its remote/cache
// counterpart. It prunes only stale entries (no wholesale wipe + re-flush), so
// an unchanged tree pays one walk. keep must come from the action result, not a
// disk-derived view (ReadDir re-merges the stale on-disk members via updateDir).
func (hfs *HashFS) RemoveStaleDirMembers(ctx context.Context, root, dir string, keep map[string]bool) error {
	dirFull := makeFullpath(root, dir)
	err := filepath.WalkDir(dirFull, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil // not materialized yet: nothing to prune
			}
			return walkErr
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == dir || keep[relSlash] {
			return nil // the directory root, or a member the new tree keeps
		}
		// A stale entry: remove it. RemoveAll covers a file, a symlink (the link,
		// not its target), or a whole stale subtree; skip descending a removed dir.
		if rmErr := os.RemoveAll(p); rmErr != nil {
			return rmErr
		}
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return err
	}
	hfs.invalidateDirCaches(dirFull)
	return nil
}

// ClearStaleFileForDirOutput removes name (and its hashfs subtree) when a
// previous build left a non-directory where a directory output is now
// declared, so the action can create its directory there.
//
// The reverse (a directory where a file output is now declared) is NOT handled:
// a directory-valued output produced without the trailing-slash convention is
// also recorded as a directory, so a directory entry under a non-slash target
// is ambiguous; clearing it is the producing rule's responsibility.
func (hfs *HashFS) ClearStaleFileForDirOutput(ctx context.Context, root, name string) error {
	fullpath := makeFullpath(root, name)
	stale := false
	if e, _, _, ok := hfs.directory.lookup(ctx, fullpath); ok {
		e.mu.Lock()
		recorded := e.err == nil
		isDir := recorded && e.isDirectory()
		e.mu.Unlock()
		switch {
		case isDir:
			return nil
		case recorded:
			stale = true
		}
	}
	if !stale {
		// No usable in-memory record (reset state, version bump, or a file
		// produced outside siso): a non-directory on disk is still stale and
		// would make MkdirAll fail ENOTDIR.
		if fi, err := hfs.OS.Lstat(ctx, fullpath); err == nil && !fi.IsDir() {
			stale = true
		}
	}
	if !stale {
		return nil
	}
	clog.Warningf(ctx, "directory output %s was a file in a previous build; removing stale file", name)
	err := hfs.RemoveAll(ctx, root, name)
	if errors.Is(err, fs.ErrNotExist) {
		// ErrNotExist is the intended post-state here, not a failure.
		return nil
	}
	return err
}

// Forget forgets cached entry for inputs under root.
func (hfs *HashFS) Forget(ctx context.Context, root string, inputs []string) {
	for _, fname := range inputs {
		fullname := makeFullpath(root, fname)
		hfs.directory.delete(ctx, fullname)
		hfs.invalidateDirCaches(fullname)
	}
}

// ForgetOutputs forgets cached entries for exact outputs under root.
// Unlike Forget, it drops directory subtrees because output directories are
// owned by the step being invalidated.
func (hfs *HashFS) ForgetOutputs(ctx context.Context, root string, outputs []string) {
	for _, fname := range outputs {
		fullname := makeFullpath(root, fname)
		hfs.directory.deleteForce(ctx, fullname)
	}
}

// ForgetMissingsInDir forgets cached entry under root/dir if it isn't
// generated files/dirs by any steps and doesn't exist on local disk.
// It is used for a step that removes files under a dir. b/350662100
func (hfs *HashFS) ForgetMissingsInDir(ctx context.Context, root, dir string) {
	hfs.invalidateDirCaches(makeFullpath(root, dir))
	inputs := []string{dir}
	var needCheck []string
	for len(inputs) > 0 {
		fname := inputs[0]
		copy(inputs, inputs[1:])
		inputs = inputs[:len(inputs)-1]
		fi, err := hfs.Stat(ctx, root, fname)
		if errors.Is(err, fs.ErrNotExist) {
			// Stat reports the path gone on local disk. If it is a cached
			// directory, Stat does not drop children, so prune any stale
			// non-generated leaves while keeping directory nodes anchored for
			// concurrent child stores.
			fullname := makeFullpath(root, fname)
			hfs.directory.deleteNotGenerated(ctx, fullname)
			continue
		}
		if err == nil {
			if fi.IsDir() {
				// Descend even into generated directories: a generated output dir
				// (cmdhash-stamped) can still hold children the step removed on
				// disk, which this reconcile must prune (b/350662100).
				dents, err := hfs.ReadDir(ctx, root, fname)
				if err != nil {
					clog.Warningf(ctx, "readdir failed for %q: %v", fname, err)
					needCheck = append(needCheck, fname)
					continue
				}
				for _, dent := range dents {
					inputs = append(inputs, filepath.ToSlash(filepath.Join(fname, dent.Name())))
				}
			}
			if fi.e.isGenerated() {
				// The entry itself is generated (owned by a step); keep it (don't
				// add to the prune list). Its non-generated removed children were
				// still queued above.
				continue
			}
		}
		needCheck = append(needCheck, fname)
	}
	err := ForgetMissingsSemaphore.Do(ctx, func(ctx context.Context) error {
		for _, fname := range needCheck {
			fullname := makeFullpath(root, fname)
			_, err := hfs.OS.Lstat(ctx, fullname)
			if errors.Is(err, fs.ErrNotExist) {
				clog.Infof(ctx, "forget missing %s", fullname)
				// Proven gone on disk (Lstat ErrNotExist): prune stale
				// non-generated entries, but keep directory nodes anchored for
				// concurrent child stores.
				hfs.directory.deleteNotGenerated(ctx, fullname)
				continue
			}
		}
		return nil
	})
	if err != nil {
		clog.Warningf(ctx, "forget missings in dir: %v", err)
	}
}

// ForgetMissings forgets cached entry for input under root
// if it doesn't exist on local disk, and returns valid inputs.
// It is currently used for deps=msvc only to workaround clang-cl issue.
// https://github.com/llvm/llvm-project/issues/58726
func (hfs *HashFS) ForgetMissings(ctx context.Context, root string, inputs []string) []string {
	availables := make([]string, 0, len(inputs))
	needCheck := make([]string, 0, len(inputs))
	for _, fname := range inputs {
		fi, err := hfs.Stat(ctx, root, fname)
		if errors.Is(err, fs.ErrNotExist) {
			// If it doesn't exist in hashfs,
			// no need to check with os.Lstat.
			clog.Infof(ctx, "remove from inputs %s: %v", fname, err)
			continue
		}
		if err == nil && (fi.IsChanged() || fi.IsMissingChecked()) {
			// it is explicit generated file.
			// no need to check on disk.
			availables = append(availables, fname)
			continue
		}
		needCheck = append(needCheck, fname)
	}

	err := ForgetMissingsSemaphore.Do(ctx, func(ctx context.Context) error {
		for _, fname := range needCheck {
			fullname := makeFullpath(root, fname)
			_, err := hfs.OS.Lstat(ctx, fullname)
			if errors.Is(err, fs.ErrNotExist) {
				clog.Infof(ctx, "forget missing %s", fullname)
				// Proven gone on disk (Lstat ErrNotExist): drop the whole stale
				// subtree. The child-preserving delete never evicts a directory
				// node, so it would leave a removed populated dir's children
				// reachable.
				hfs.directory.deleteForce(ctx, fullname)
				hfs.invalidateDirCaches(fullname)
				continue
			}
			fi, err := hfs.Stat(ctx, root, fname)
			if err == nil {
				fi.e.mu.Lock()
				fi.e.isMissingChecked = true
				fi.e.mu.Unlock()
			}
			availables = append(availables, fname)
		}
		return nil
	})
	if err != nil {
		clog.Warningf(ctx, "forget missings: %v", err)
	}
	return availables
}

// Availables returns valid inputs (i.e. exist in hashfs).
func (hfs *HashFS) Availables(ctx context.Context, root string, inputs []string) []string {
	availables := make([]string, 0, len(inputs))
	for _, fname := range inputs {
		if ctx.Err() != nil {
			// Context canceled; return what we have so far
			// rather than logging warnings for every
			// remaining input.
			return availables
		}
		_, err := hfs.Stat(ctx, root, fname)
		if errors.Is(err, fs.ErrNotExist) {
			// If it doesn't exist in hashfs,
			// no need to check with os.Lstat.
			clog.Infof(ctx, "remove from inputs %s: %v", fname, err)
			continue
		}
		availables = append(availables, fname)
	}
	return availables
}

// escapesRoot reports whether path lies outside the workspace rooted
// at root.
func escapesRoot(root, path string) bool {
	return !strings.HasPrefix(path, root+"/")
}

// resolveEscapingSymlink follows a symlink chain that escapes root,
// resolving through external targets (e.g. ../.cipd/pkgs/..), and
// returns me updated with the final resolved data. The caller must
// verify that e is a symlink whose first hop escapes root.
func (hfs *HashFS) resolveEscapingSymlink(ctx context.Context, root, fname string, e *entry, me merkletree.Entry) (merkletree.Entry, error) {
	name := filepath.Join(root, fname)
	elink := e
	for range maxSymlinks {
		tname := makeFullpath(filepath.Dir(name), elink.target)
		if log.V(1) {
			clog.Infof(ctx, "symlink %s -> %s", name, tname)
		}
		if !escapesRoot(root, tname) {
			break
		}
		// symlink to outside of workspace (e.g. ../.cipd/pkgs/..)
		name = tname
		var ok bool
		elink, _, _, ok = hfs.directory.lookup(ctx, name)
		if ok {
			if log.V(2) {
				clog.Infof(ctx, "tree cache hit %s", name)
			}
		} else {
			elink = newLocalEntry()
			elink.init(ctx, name, hfs.executables, hfs.OS)
			if log.V(1) {
				clog.Infof(ctx, "tree new entry %s", name)
			}
			var err error
			elink, err = hfs.directory.store(ctx, name, elink)
			if err != nil {
				return merkletree.Entry{}, err
			}
			hfs.digester.lazyCompute(ctx, name, elink)
		}
		if elink.err != nil || !elink.isSymlink() {
			break
		}
	}
	clog.Infof(ctx, "resolve symlink %s to %s", fname, name)
	hfs.digester.compute(ctx, name, elink)
	d := elink.digest()
	me.Data = digest.NewData(elink.src, d)
	me.IsExecutable = elink.mode&0111 != 0
	me.Target = elink.target
	return me, nil
}

// Entries gets merkletree entries for inputs at root.
// it won't return entries symlink escaped from root.
// root can be an empty string "" when inputs are absolute paths.
func (hfs *HashFS) Entries(ctx context.Context, root string, inputs []string) ([]merkletree.Entry, error) {
	ctx, span := trace.NewSpan(ctx, "fs-entries")
	defer span.Close(nil)

	inputs = hfs.expandDirInputs(ctx, root, inputs)
	ents, err := hfs.resolveInputEntries(ctx, root, inputs)
	if err != nil {
		return nil, err
	}
	return hfs.buildMerkletreeEntries(ctx, root, inputs, ents)
}

// expandDirInputs replaces each trailing-slash directory-target input with the
// files it contains, recursively, because REAPI input trees are built from
// files. Inputs without a trailing slash are returned unchanged.
func (hfs *HashFS) expandDirInputs(ctx context.Context, root string, inputs []string) []string {
	hasDir := false
	for _, in := range inputs {
		if strings.HasSuffix(in, "/") {
			hasDir = true
			break
		}
	}
	if !hasDir {
		return inputs
	}
	fsys := hfs.FileSystem(ctx, root)
	expanded := make([]string, 0, len(inputs))
	for _, input := range inputs {
		if !strings.HasSuffix(input, "/") {
			expanded = append(expanded, input)
			continue
		}
		dir := strings.TrimSuffix(input, "/")
		cacheKey := makeFullpath(root, dir)
		if v, ok := hfs.dirInputCache.Load(cacheKey); ok {
			expanded = append(expanded, v.([]string)...)
			continue
		}
		var files, subdirs []string
		expandDirInputsWalks.Add(1)
		err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != dir {
					subdirs = append(subdirs, p)
				}
				return nil
			}
			files = append(files, p)
			return nil
		})
		if err != nil {
			// Fall back to the directory path so resolveInputEntries surfaces
			// the missing/erroring entry.
			clog.Warningf(ctx, "expand dir input %s: %v", input, err)
			expanded = append(expanded, dir)
			continue
		}
		if len(files) == 0 {
			// Keep the bare dir so an empty directory input is still
			// represented in the input tree. Not cached: re-walking is cheap.
			expanded = append(expanded, dir)
			continue
		}
		// Also represent empty subdirectories (those with no file beneath
		// them) so a remote action's input tree matches local disk; the output
		// side preserves empty dirs too (see dirOutputTree). Mark every
		// directory that holds a file, then keep the rest.
		if len(subdirs) > 0 {
			withFile := make(map[string]bool, len(files))
			for _, f := range files {
				for pd := path.Dir(f); len(pd) > len(dir); pd = path.Dir(pd) {
					if withFile[pd] {
						break
					}
					withFile[pd] = true
				}
			}
			for _, sd := range subdirs {
				if !withFile[sd] {
					files = append(files, sd)
				}
			}
		}
		// files is built fresh per walk and never mutated, so it is safe to
		// share from the cache.
		hfs.dirInputCache.Store(cacheKey, files)
		hfs.dirInputCached.Store(true)
		expanded = append(expanded, files...)
	}
	return expanded
}

// expandDirInputsWalks counts directory-input tree walks done by
// expandDirInputs; it backs the tests that verify the once-per-build walk.
var expandDirInputsWalks atomic.Int64

// dirEffectiveMtimeWalks counts subtree walks done by DirEffectiveMtime; it
// backs the tests that verify the cache is hit and invalidated.
var dirEffectiveMtimeWalks atomic.Int64

// DirEffectiveMtime returns the maximum ModTime over the subtree rooted at dir
// (exec-root-relative, no trailing slash). A directory's own mtime does not move
// when a deep descendant's content changes, so up-to-date checks need this
// subtree aggregate. The result is memoized per build and dropped on any
// mutation under dir (see invalidateDirCaches). On a walk error it returns the
// error and caches nothing, so a transient read failure is not memoized as a
// timestamp.
func (hfs *HashFS) DirEffectiveMtime(ctx context.Context, root, dir string) (time.Time, error) {
	cacheKey := makeFullpath(root, dir)
	// Set the gate before the box exists so invalidateDirCaches never skips a
	// live box; the gate only short-circuits the no-dir-targets case, never
	// correctness.
	hfs.dirMtimeCached.Store(true)
	boxAny, _ := hfs.dirMtimeCache.LoadOrStore(cacheKey, &dirMtimeBox{})
	box := boxAny.(*dirMtimeBox)
	gen := box.gen.Load()
	if s := box.snap.Load(); s != nil && s.gen == gen {
		return s.mtime, nil
	}
	dirEffectiveMtimeWalks.Add(1)
	maxMtime, err := dirEffectiveMtimeWalk(hfs.FileSystem(ctx, root), dir)
	if err != nil {
		return time.Time{}, err
	}
	if dirMtimeAfterWalkHook != nil {
		dirMtimeAfterWalkHook(cacheKey)
	}
	// Stamp the snapshot with the generation observed BEFORE the walk. An
	// overlapping mutation during the walk advances box.gen, so the next read
	// sees s.gen != box.gen, rejects this snapshot, and re-walks: a walk that
	// raced a mutation is never served as fresh, so no stale too-low mtime sticks.
	box.snap.Store(&dirMtimeSnap{gen: gen, mtime: maxMtime})
	return maxMtime, nil
}

// dirEffectiveMtimeWalk walks the subtree rooted at dir over fsys and returns
// the maximum ModTime across every entry. It surfaces (does not swallow) a walk
// error so callers can treat an unreadable tree as not-up-to-date.
func dirEffectiveMtimeWalk(fsys fs.FS, dir string) (time.Time, error) {
	var maxMtime time.Time
	err := fs.WalkDir(fsys, dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(maxMtime) {
			maxMtime = info.ModTime()
		}
		return nil
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("walk dir %s: %w", dir, err)
	}
	return maxMtime, nil
}

// invalidateDirCaches drops cached directory-input expansions and cached
// directory effective mtimes whose directory overlaps any of the mutated full
// paths. Both caches derive from a directory's whole subtree, so a mutation at,
// under, or above a cached directory must drop it.
func (hfs *HashFS) invalidateDirCaches(fullpaths ...string) {
	inputCached := hfs.dirInputCached.Load()
	mtimeCached := hfs.dirMtimeCached.Load()
	if !inputCached && !mtimeCached {
		return
	}
	overlaps := func(dir string) bool {
		for _, p := range fullpaths {
			if p == dir || pathHasPrefix(p, dir) || pathHasPrefix(dir, p) {
				return true
			}
		}
		return false
	}
	if inputCached {
		hfs.dirInputCache.Range(func(k, _ any) bool {
			if dir := k.(string); overlaps(dir) {
				hfs.dirInputCache.Delete(dir)
			}
			return true
		})
	}
	if mtimeCached {
		// Bump the generation rather than Delete: the box must persist so a bump
		// that races a not-yet-stored walk still invalidates its snapshot (a
		// Delete would miss the absent key, then the stale walk would Store).
		hfs.dirMtimeCache.Range(func(k, v any) bool {
			if dir := k.(string); overlaps(dir) {
				v.(*dirMtimeBox).gen.Add(1)
			}
			return true
		})
	}
}

// pathHasPrefix reports whether p is at or under the directory prefix
// (component-aware: "a/b" is under "a", "a/bc" is not).
func pathHasPrefix(p, prefix string) bool {
	return strings.HasPrefix(p, prefix+"/")
}

// resolveInputEntries looks up or creates entries for each input,
// kicks off concurrent digest computation for regular files that
// need it, and waits for all digests to finish before returning.
func (hfs *HashFS) resolveInputEntries(ctx context.Context, root string, inputs []string) ([]*entry, error) {
	ents := make([]*entry, 0, len(inputs))
	var wg sync.WaitGroup
	var nwait int
	for _, input := range inputs {
		fname := makeFullpath(root, input)
		e, _, _, ok := hfs.directory.lookup(ctx, fname)
		if ok {
			if log.V(2) {
				clog.Infof(ctx, "tree cache hit %s", fname)
			}
			ents = append(ents, e)
			if e.mode.IsRegular() {
				e.mu.RLock()
				ready := !e.d.IsZero()
				e.mu.RUnlock()
				if !ready {
					hfs.startDigest(ctx, fname, e, &wg)
					nwait++
				}
			}
			continue
		}
		e = newLocalEntry()
		e.init(ctx, fname, hfs.executables, hfs.OS)
		if errors.Is(e.err, context.Canceled) {
			return nil, e.err
		}
		if log.V(1) {
			clog.Infof(ctx, "tree new entry %s", fname)
		}
		ee, err := hfs.directory.store(ctx, fname, e)
		if err != nil {
			// store may fail for missing dir. b/468142748
			clog.Warningf(ctx, "entry %s %v: %v", fname, e.err, err)
			ents = append(ents, e)
			continue
		}
		ents = append(ents, ee)
		hfs.startDigest(ctx, fname, ee, &wg)
		nwait++
	}
	_, wspan := trace.NewSpan(ctx, "fs-entries-wait")
	wg.Wait()
	wspan.SetAttr("waits", nwait)
	wspan.Close(nil)
	return ents, nil
}

// startDigest spawns a goroutine that computes the digest for e.
// The goroutine closure lives in its own function so the caller's
// loop variable e is not forced onto the heap. Inlining this into
// resolveInputEntries causes escape analysis to promote e to the
// heap on every iteration (capturing by ref, assign=true), because
// the loop reassigns e and the closure could observe any value.
func (hfs *HashFS) startDigest(ctx context.Context, fname string, e *entry, wg *sync.WaitGroup) {
	wg.Go(func() {
		hfs.digester.compute(ctx, fname, e)
	})
}

// buildMerkletreeEntries converts resolved entries to merkletree format,
// filtering entries with errors and resolving symlinks that escape root.
// inputs are the original relative paths (used for merkletree entry names).
func (hfs *HashFS) buildMerkletreeEntries(ctx context.Context, root string, inputs []string, ents []*entry) ([]merkletree.Entry, error) {
	entries := make([]merkletree.Entry, 0, len(inputs))
	for i, e := range ents {
		fname := inputs[i]
		d := e.digest()
		if e.err != nil || (d.IsZero() && !e.isSymlink() && !e.isDirectory()) {
			// TODO(b/435555841): hard fail instead
			if e.entryErrLogged.CompareAndSwap(false, true) {
				clog.Warningf(ctx, "missing %s data:%v target:%q: %v", fname, e.d, e.target, e.err)
			}
			continue
		}
		me := merkletree.Entry{
			Name:         fname,
			Data:         digest.NewData(e.src, d),
			IsExecutable: e.mode&0111 != 0,
			Target:       e.target,
		}
		if e.isSymlink() {
			name := filepath.Join(root, fname)
			tname := makeFullpath(filepath.Dir(name), e.target)
			if escapesRoot(root, tname) {
				var err error
				me, err = hfs.resolveEscapingSymlink(ctx, root, fname, e, me)
				if err != nil {
					return nil, err
				}
			}
		}
		entries = append(entries, me)
	}
	return entries, nil
}

// digestFromDiskContentReads counts regular-file content reads done by
// DigestFromDisk and digestForTree; it backs the tests that verify cached
// digests are not redundantly re-read.
var digestFromDiskContentReads atomic.Int64

// DigestFromDisk computes the content digest of a path, reading a regular file
// fresh from disk and returning a whole-tree digest for a directory (reusing
// each member's cached digest when size and mtime are unchanged; use
// DirContentDigest when that mtime/size reuse is not acceptable).
func (hfs *HashFS) DigestFromDisk(ctx context.Context, root, fname string) (digest.Digest, error) {
	fullname := makeFullpath(root, fname)
	fi, err := hfs.OS.Lstat(ctx, fullname)
	if err != nil {
		return digest.Digest{}, err
	}
	if fi.IsDir() {
		return hfs.dirTreeDigest(ctx, root, fname, true)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		target, err := hfs.OS.Readlink(ctx, fullname)
		if err != nil {
			return digest.Digest{}, err
		}
		d := digest.FromBytes(fname, []byte(target))
		return d.Digest(), nil
	}
	src := hfs.OS.FileSource(fullname, fi.Size())
	digestFromDiskContentReads.Add(1)
	data, err := localDigest(ctx, src, fname)
	if err != nil {
		return digest.Digest{}, err
	}
	d := data.Digest()
	// Guard on e.err == nil: a lookup through a missing ancestor returns the
	// shared missingEntry sentinel, and writing onto it would corrupt state
	// shared across paths.
	if e, _, _, ok := hfs.directory.lookup(ctx, fullname); ok {
		e.mu.Lock()
		if e.err == nil {
			e.d = d
		}
		e.mu.Unlock()
	}
	return d, nil
}

// DirContentDigest computes a directory's tree digest content-exactly, reading
// every member from disk (no mtime/size reuse), for restat_content.
func (hfs *HashFS) DirContentDigest(ctx context.Context, root, dir string) (digest.Digest, error) {
	return hfs.dirTreeDigest(ctx, root, dir, false)
}

// digestForTree returns fname's content digest and disk-fresh mode for the
// tree digest. The mode is always disk-fresh so an exec-bit chmod (ctime, not
// mtime) is reflected. When reuseCache is true the cached digest is reused if
// mtime and size match disk (restat fast path); when false the content is
// always read (content-exact, for restat_content). A read updates the cache.
func (hfs *HashFS) digestForTree(ctx context.Context, root, fname string, reuseCache bool) (digest.Digest, fs.FileMode, error) {
	fullname := makeFullpath(root, fname)
	fi, err := hfs.OS.Lstat(ctx, fullname)
	if err != nil {
		return digest.Digest{}, 0, err
	}
	mode := fi.Mode()
	if reuseCache {
		if e, _, _, ok := hfs.directory.lookup(ctx, fullname); ok {
			e.mu.RLock()
			cached, emtime, esize, eerr := e.d, e.mtime, e.size, e.err
			e.mu.RUnlock()
			if eerr == nil && !cached.IsZero() && esize == fi.Size() && emtime.Equal(fi.ModTime()) {
				return cached, mode, nil
			}
		}
	}
	src := hfs.OS.FileSource(fullname, fi.Size())
	digestFromDiskContentReads.Add(1)
	data, err := localDigest(ctx, src, fname)
	if err != nil {
		return digest.Digest{}, 0, err
	}
	d := data.Digest()
	if e, _, _, ok := hfs.directory.lookup(ctx, fullname); ok {
		e.mu.Lock()
		if e.err == nil {
			e.d = d
		}
		e.mu.Unlock()
	}
	return d, mode, nil
}

// dirTreeDigest computes a deterministic digest for a directory by combining
// each member's path, content digest, and mode, so it is independent of mtimes.
// reuseCache is forwarded to digestForTree (false is content-exact).
func (hfs *HashFS) dirTreeDigest(ctx context.Context, root, dir string, reuseCache bool) (digest.Digest, error) {
	fsys := hfs.FileSystem(ctx, root)
	// Sort by path explicitly: fs.WalkDir's lexical-order guarantee does not
	// hold here because FileSystem.ReadDir does not return sorted entries.
	type fileEntry struct {
		relPath string
		path    string
		info    fs.FileInfo
	}
	var entries []fileEntry
	// Hash subdirectory paths too, so a structural change (an empty subdir
	// added/removed/renamed) is reflected in the digest. Only paths, not
	// mtimes (a directory's mtime bumps on any child change).
	var subdirs []string
	dirPrefix := dir + "/"
	err := fs.WalkDir(fsys, dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir {
				subdirs = append(subdirs, strings.TrimPrefix(path, dirPrefix))
			}
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if !info.Mode().IsRegular() && info.Mode().Type() != fs.ModeSymlink {
			return nil
		}
		entries = append(entries, fileEntry{
			relPath: strings.TrimPrefix(path, dirPrefix),
			path:    path,
			info:    info,
		})
		return nil
	})
	if err != nil {
		return digest.Digest{}, fmt.Errorf("tree digest %s: %w", dir, err)
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].relPath < entries[j].relPath
	})
	sort.Strings(subdirs)
	h := sha256.New()
	for _, sd := range subdirs {
		fmt.Fprintf(h, "d\x00%s\n", sd)
	}
	var totalSize int64
	for _, fe := range entries {
		// Hash both the target path and the resolved content, so both
		// retargeting and content changes through the symlink are detected.
		if fe.info.Mode().Type() == fs.ModeSymlink {
			target, lerr := hfs.OS.Readlink(ctx, filepath.Join(root, fe.path))
			if lerr != nil {
				if errors.Is(lerr, fs.ErrNotExist) {
					// Member vanished between the walk and this read; skip it
					// (see the regular-file branch below).
					continue
				}
				return digest.Digest{}, fmt.Errorf("tree digest %s: readlink %s: %w", dir, fe.path, lerr)
			}
			fullpath := filepath.Join(root, fe.path)
			resolved, everr := filepath.EvalSymlinks(fullpath)
			if everr != nil {
				// Dangling symlink: just hash the target path.
				fmt.Fprintf(h, "l\x00%s\x00%s\n", fe.relPath, target)
				continue
			}
			// The locality boundary is the digested directory, not the
			// workspace root: its tree digest must depend only on what lives
			// inside it. dp is relative to dir (the locality test); rp is
			// relative to root (the disk reads below).
			rp, rerr := filepath.Rel(root, resolved)
			dp, derr := filepath.Rel(filepath.Join(root, dir), resolved)
			if rerr != nil || derr != nil || !filepath.IsLocal(dp) {
				// Resolves outside the digested directory: hash the target
				// path only, never read external content or recurse into an
				// external/ancestor directory. A target also inside this tree
				// is reflected via its own walk entry.
				fmt.Fprintf(h, "l\x00%s\x00%s\n", fe.relPath, target)
				continue
			}
			// A symlink to a directory must not be followed: dirTreeDigest
			// would recurse on a link to an ancestor/itself and overflow the
			// stack. Its in-tree files are already hashed by the walk; hash
			// the resolved path so a retarget is still detected.
			if rfi, lerr := hfs.OS.Lstat(ctx, makeFullpath(root, rp)); lerr == nil && rfi.IsDir() {
				fmt.Fprintf(h, "d\x00%s\x00%s\x00%s\n", fe.relPath, target, rp)
				continue
			}
			fd, _, ferr := hfs.digestForTree(ctx, root, rp, reuseCache)
			if ferr != nil {
				fmt.Fprintf(h, "l\x00%s\x00%s\n", fe.relPath, target)
				continue
			}
			fmt.Fprintf(h, "l\x00%s\x00%s\x00%s\n", fe.relPath, target, fd.Hash)
			totalSize += fd.SizeBytes
			continue
		}
		fd, fmode, ferr := hfs.digestForTree(ctx, root, fe.path, reuseCache)
		if ferr != nil {
			if errors.Is(ferr, fs.ErrNotExist) {
				// Member renamed/deleted on disk after hashfs cached this
				// directory's listing (updateDir adds names but never prunes
				// vanished ones). Skip it rather than failing the whole digest.
				continue
			}
			return digest.Digest{}, fmt.Errorf("tree digest %s: %w", dir, ferr)
		}
		// Fold in the disk-fresh exec bits: an exec-bit chmod bumps ctime not
		// mtime, so the cached content digest stays valid but the mode change
		// would otherwise be missed.
		fmt.Fprintf(h, "f\x00%s\x00%s\x00%o\n", fe.relPath, fd.Hash, fmode&0111)
		totalSize += fd.SizeBytes
	}
	sum := h.Sum(nil)
	return digest.Digest{
		Hash:      hex.EncodeToString(sum),
		SizeBytes: totalSize,
	}, nil
}

// UpdateEntry is an entry for Update.
type UpdateEntry struct {
	Name string

	// if Entry is nil, use local disk (from RetrieveUpdateEntriesFromLocal), so need to calculate digest from file.
	// If Entry is not nil, use digest in Entry, rather than calculating digest from file.
	Entry *merkletree.Entry

	Mode        fs.FileMode
	ModTime     time.Time
	CmdHash     []byte
	EdgeHash    []byte
	Action      digest.Digest
	UpdatedTime time.Time
	IsChanged   bool

	// IsLocal=true uses Entry, but assumes file exists on local,
	// to avoid unnecessary flush operation.
	IsLocal bool
}

func (e UpdateEntry) String() string {
	var buf strings.Builder
	fmt.Fprintf(&buf, "%q ", e.Name)
	if e.Entry != nil {
		switch {
		case !e.Entry.Data.IsZero():
			fmt.Fprintf(&buf, "file=%s ", e.Entry.Data.Digest())
		case e.Entry.Target != "":
			fmt.Fprintf(&buf, "symlink=%s ", e.Entry.Target)
		default:
			fmt.Fprintf(&buf, "dir ")
		}
	} else {
		fmt.Fprintf(&buf, "local ")
	}
	fmt.Fprintf(&buf, "mode=%s ", e.Mode)
	fmt.Fprintf(&buf, "mtime=%s ", e.ModTime.Format(time.RFC3339Nano))
	fmt.Fprintf(&buf, "cmdhash=%s ", base64.StdEncoding.EncodeToString(e.CmdHash))
	fmt.Fprintf(&buf, "edgehash=%s ", base64.StdEncoding.EncodeToString(e.EdgeHash))
	fmt.Fprintf(&buf, "action=%s ", e.Action)
	if !e.ModTime.Equal(e.UpdatedTime) {
		fmt.Fprintf(&buf, "updated_time=%s ", e.UpdatedTime.Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&buf, "changed=%t is_local=%t", e.IsChanged, e.IsLocal)
	return buf.String()
}

// newEntryFromUpdate creates an entry from an UpdateEntry that has
// a non-nil Entry (i.e. from remote execution, not local disk).
func newEntryFromUpdate(ent UpdateEntry) *entry {
	lready := make(chan bool, 1)
	if ent.IsLocal {
		close(lready)
	} else {
		lready <- true
	}
	e := &entry{
		lready:      lready,
		mtime:       ent.ModTime,
		mode:        ent.Mode,
		cmdhash:     ent.CmdHash,
		edgehash:    ent.EdgeHash,
		action:      ent.Action,
		updatedTime: ent.UpdatedTime,
		isChanged:   ent.IsChanged,
	}
	switch {
	case !ent.Entry.Data.IsZero():
		if ent.Entry.IsExecutable {
			e.mode |= 0111
		}
		e.size = ent.Entry.Data.Digest().SizeBytes
		e.local = ent.IsLocal
		e.src = ent.Entry.Data
		e.d = ent.Entry.Data.Digest()
	case ent.Entry.Target != "":
		e.mode |= fs.ModeSymlink
		e.local = true
		e.target = ent.Entry.Target
	default: // directory
		e.mode |= fs.ModeDir
		// Respect IsLocal like the regular-file case: a remote dir output
		// (output_local=false) lives only in CAS and must reload as
		// build-without-bytes, not as a missing output-needed file.
		e.local = ent.IsLocal
		e.directory = &directory{}
	}
	return e
}

// Update updates cache information for entries under workspaceRoot.
func (hfs *HashFS) Update(ctx context.Context, workspaceRoot string, entries []UpdateEntry) error {
	ctx, span := trace.NewSpan(ctx, "fs-update")
	defer span.Close(nil)
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	default:
	}
	hfs.clean.Store(false)

	// sort inputs, so update dir containing files first. b/300385880
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name < entries[j].Name
	})

	if hfs.opt.CartFS != nil {
		start := time.Now()
		hfs.cartfsRegister(ctx, workspaceRoot, entries, cartfsutil.UrgencyOnAccess)
		clog.Infof(ctx, "cartfsRegister took %s for %d entries", time.Since(start), len(entries))
	}

	committed := make([]string, 0, len(entries))
	for _, ent := range entries {
		clog.Infof(ctx, "update %v", ent)
		fname := filepath.ToSlash(filepath.Join(workspaceRoot, ent.Name))
		e, err := hfs.resolveUpdateEntry(ctx, workspaceRoot, fname, ent)
		if e == nil {
			if err != nil {
				return err
			}
			continue // warning already logged
		}
		if err = hfs.commitEntry(ctx, fname, e); err != nil {
			return err
		}
		if err := hfs.updateMtimeIfNeeded(ctx, fname, e, ent); err != nil {
			return err
		}
		committed = append(committed, fname)
	}
	// A committed output can add a file under a cached directory input; drop
	// the stale expansions. Batched over all committed paths so a many-output
	// action does not rescan the cache per file.
	hfs.invalidateDirCaches(committed...)
	return nil
}

// cartfsRegister registers file entries into Cartfs.
// marking successfully inserted entries as local.
func (hfs *HashFS) cartfsRegister(ctx context.Context, workspaceRoot string, entries []UpdateEntry, urgency cartfsutil.Urgency) {
	start := time.Now()
	var numUpdates int
	defer func() {
		clog.Infof(ctx, "cartfsRegister took %v for %d entries (registered=%d, urgency=%v)",
			time.Since(start), len(entries), numUpdates, urgency)
	}()

	// TODO: pass UpdateEntry so artfs can set mtime?
	var updates []*cartfsutil.Registration
	var updateIdx []int
	var nFromLocals, nNonFiles int
	for i, ent := range entries {
		if ent.Entry == nil {
			// UpdateEntry was captured by RetrieveUpdateEntriesFromLocal
			// so file already exist on local disk
			nFromLocals++
			continue
		}
		if ent.Entry.Data.IsZero() {
			// symlink or dir. handled in usual way.
			nNonFiles++
			continue
		}
		updateIdx = append(updateIdx, i)
		updates = append(updates, &cartfsutil.Registration{
			Entry:   *ent.Entry,
			Urgency: urgency,
		})
	}
	if len(updates) > 0 {
		numUpdates = len(updates)
		err := hfs.opt.CartFS.RegisterFiles(ctx, workspaceRoot, updates)
		if err != nil {
			clog.Warningf(ctx, "cartfs register %d under %s: %v", len(updates), workspaceRoot, err)
		} else {
			clog.Infof(ctx, "cartfs register %d under %s", len(updates), workspaceRoot)
			// cartfsfs registered the update, so we can assume
			// these files exist locally.
			for ui, ei := range updateIdx {
				if updates[ui].Err != nil {
					clog.Warningf(ctx, "cartfs register %q: %v", updates[ui].Entry.Name, updates[ui].Err)
					continue
				}
				entries[ei].IsLocal = true
			}
		}
	} else {
		clog.Warningf(ctx, "cartfs register 0 from_local=%d not_file=%d", nFromLocals, nNonFiles)
	}
}

// resolveUpdateEntry returns the entry to store for an UpdateEntry.
// Returns (nil, nil) if the entry was not found (warning already logged).
// Returns (nil, err) on fatal errors like context cancellation.
func (hfs *HashFS) resolveUpdateEntry(ctx context.Context, workspaceRoot, fname string, ent UpdateEntry) (*entry, error) {
	if ent.Entry != nil {
		return newEntryFromUpdate(ent), nil
	}
	// Entry was captured by RetrieveUpdateEntriesFromLocal,
	// so look up the existing entry.
	e, _, _, ok := hfs.dirLookup(ctx, workspaceRoot, ent.Name)
	if !ok {
		clog.Warningf(ctx, "failed to update: no entry %s", ent.Name)
		return nil, nil
	}
	if e.getMtime().Equal(ent.ModTime) || e.getDir() != nil {
		// Mtime unchanged or directory. Reuse existing entry,
		// including mode from the update.
		e.mu.Lock()
		e.applyUpdateMetadata(ent)
		e.mode = ent.Mode
		e.mu.Unlock()
	} else {
		// Mtime changed on a non-directory, re-init from disk.
		// Mode comes from init(), not the update.
		// No lock needed: entry is freshly created, not yet visible.
		e = newLocalEntry()
		e.init(ctx, fname, hfs.executables, hfs.OS)
		e.applyUpdateMetadata(ent)
	}
	if errors.Is(e.err, context.Canceled) {
		return nil, e.err
	}
	return e, nil
}

// updateMtimeIfNeeded updates the mtime on disk after storing an entry.
// Directories always get mtime updated. Regular local changed files
// get mtime updated. Symlinks are skipped since os.Chtimes would update
// the target's mtime, invalidating it in .siso_fs_state.
func (hfs *HashFS) updateMtimeIfNeeded(ctx context.Context, fname string, e *entry, ent UpdateEntry) error {
	if e.isDirectory() {
		err := hfs.OS.Chtimes(ctx, fname, time.Time{}, ent.ModTime)
		if err != nil {
			clog.Warningf(ctx, "failed to update dir mtime %s: %v", fname, err)
		}
		return nil
	}
	if !ent.IsLocal || !e.isChanged || e.isSymlink() {
		return nil
	}
	err := hfs.OS.Chtimes(ctx, fname, time.Time{}, e.getMtime())
	if errors.Is(err, fs.ErrNotExist) {
		clog.Warningf(ctx, "failed to update mtime of %s: %v", fname, err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to update mtime of %s: %w", fname, err)
	}
	return nil
}

// RetrieveUpdateEntries gets UpdateEntry for fnames at root.
//
// It skips only fnames that are absent from BOTH the hashFS cache and local
// disk. Such a name contributes nothing to the snapshot anyway (Entries drops
// entries whose stat errored), and statting+storing it here would install a
// negative (ErrNotExist) entry in the shared hashFS. In racing mode that races
// a concurrent local racer producing the same output and poisons its entry — in
// particular the depfile, which carries no cmdhash and so is unprotected in
// shouldKeep — surfacing as a spurious "failed to get depfile". A name hashFS
// already has an entry for (e.g. a remote output left in hashFS/CAS but not
// materialized locally) is kept, so its cached digest stays in the snapshot that
// RecordPreOutputs feeds to restat_content (used by the racing remote winner in
// runRacing, which records outputs even though SkipRecordOutputs is set).
func (hfs *HashFS) RetrieveUpdateEntries(ctx context.Context, root string, fnames []string) []UpdateEntry {
	ctx, span := trace.NewSpan(ctx, "fs-update-entries")
	defer span.Close(nil)
	existing := make([]string, 0, len(fnames))
	for _, fname := range fnames {
		fullname := makeFullpath(root, fname)
		if _, _, _, ok := hfs.directory.lookup(ctx, fullname); ok {
			// cached in hashFS (maybe a remote output not on local disk).
			existing = append(existing, fname)
			continue
		}
		if _, err := hfs.OS.Lstat(ctx, fullname); err == nil {
			existing = append(existing, fname)
		}
	}
	ents, err := hfs.Entries(ctx, root, existing)
	if err != nil {
		clog.Warningf(ctx, "failed to get entries: %v", err)
	}
	entries := make([]UpdateEntry, 0, len(ents))
	for _, ent := range ents {
		fi, err := hfs.Stat(ctx, root, ent.Name)
		if err != nil {
			clog.Warningf(ctx, "failed to stat %s: %v", ent.Name, err)
			continue
		}
		entries = append(entries, UpdateEntry{
			Name:        ent.Name,
			Entry:       &ent,
			Mode:        fi.Mode(),
			ModTime:     fi.ModTime(),
			CmdHash:     fi.CmdHash(),
			EdgeHash:    fi.EdgeHash(),
			Action:      fi.Action(),
			UpdatedTime: fi.UpdatedTime(),
			IsChanged:   fi.IsChanged(),
		})
	}
	return entries
}

// RetrieveUpdateEntriesFromLocal gets UpdateEntry for fnames at root from local disk.
// It is intended to be used for local execution outputs in cmd.RecordOutputsFromLocal.
// It won't wait for digest calculation for entries, so UpdateEntry's Entry
// will be nil.
// It will forget recorded enties when err (doesn't exist or so).
func (hfs *HashFS) RetrieveUpdateEntriesFromLocal(ctx context.Context, root string, fnames []string) []UpdateEntry {
	ctx, span := trace.NewSpan(ctx, "fs-update-entries-from-local")
	defer span.Close(nil)

	ents := make([]UpdateEntry, 0, len(fnames))
	// invalidate hashfs cache for all fnames and its missing parents.
	// Keep track of visited parent directories to avoid redundant Lstat/Stat/delete operations.
	visitedDirs := make(map[string]struct{})
	for _, fname := range fnames {
		// Check context before modifying hashfs.  In racing mode
		// the context may be canceled when the remote side wins,
		// and proceeding with a canceled context would delete
		// hashfs entries (via directory.delete below) without being
		// able to re-create them (Lstat/Stat will fail on the
		// canceled context), orphaning entries from concurrent steps.
		if ctx.Err() != nil {
			return ents
		}
		fullname := makeFullpath(root, fname)
		lfi, err := hfs.OS.Lstat(ctx, fullname)
		if errors.Is(err, fs.ErrNotExist) {
			clog.Warningf(ctx, "missing local %s: %v", fname, err)
			// The path itself is gone on disk, so any cached subtree under it is
			// stale and must go - force-remove it. The child-preserving delete is
			// only correct for ancestor negative-cache clearing below (where the
			// parent still exists on disk); here it would early-return on a
			// populated directory and leave deleted children reachable.
			hfs.directory.deleteForce(ctx, fullname)
			continue
		} else if err != nil {
			// Lstat failed for a reason other than ErrNotExist
			// (e.g. context canceled). We can't determine the
			// on-disk state, so skip this file without modifying
			// hashfs to avoid orphaning entries from concurrent
			// steps that share the same parent directory.
			clog.Warningf(ctx, "failed to access local %s: %v", fname, err)
			continue
		}
		if !lfi.IsDir() {
			// The path is now a regular file. Force-remove any stale entry,
			// including a cached directory subtree, so it can be re-recorded as
			// the file; the child-preserving delete would leave the stale
			// directory behind (ReadFile would then fail with "no src").
			hfs.directory.deleteForce(ctx, fullname)
		}
		// clear negative cache in parent directories
		pathname := filepath.ToSlash(filepath.Dir(fullname))
		for {
			// Skip if the directory has already been processed in this call.
			if _, ok := visitedDirs[pathname]; ok {
				break
			}
			_, lerr := hfs.OS.Lstat(ctx, pathname)
			if lerr != nil {
				// Can't determine on-disk state (context
				// canceled, permission error, etc). Stop
				// clearing to avoid incorrectly deleting
				// hashfs directory entries, which would
				// orphan children from concurrent steps.
				break
			}
			_, err = hfs.Stat(ctx, "", pathname)
			visitedDirs[pathname] = struct{}{}
			if errors.Is(err, lerr) {
				// if err matches with local err,
				// no need to invalidate hashfs dir.
				break
			}
			// Clearing a parent's stale negative cache; delete never evicts a
			// directory node (a concurrent step may have recorded, or be recording,
			// a sibling under it), only a non-directory (negative) entry.
			hfs.directory.delete(ctx, pathname)
			parent := filepath.ToSlash(filepath.Dir(pathname))
			if parent == pathname || parent == "/" || parent == "" || parent == "." {
				// nothing to do more.
				break
			}
			pathname = parent
		}
		ent := UpdateEntry{
			Name:    fname,
			Mode:    lfi.Mode(),
			ModTime: lfi.ModTime(),
			IsLocal: true,
		}
		ents = append(ents, ent)
	}
	// capture hashfs for all fnames after all missing entries, parents
	// are invalidated in the above loop.
	//
	// needCompute=false: only cmdhash/edgehash/action/updatedTime/
	// isChanged are read below, none needing a digest. The following
	// Update replaces this entry, so digesting it here would just be a
	// duplicate open+read of a file Update digests again.
	for i, ent := range ents {
		fi, err := hfs.stat(ctx, root, ent.Name, statOpts{needCompute: false})
		if err != nil {
			clog.Warningf(ctx, "failed to stat after invalidate %s: %v", ent.Name, err)
		} else {
			ent.CmdHash = fi.CmdHash()
			ent.EdgeHash = fi.EdgeHash()
			ent.Action = fi.Action()
			ent.UpdatedTime = fi.UpdatedTime()
			ent.IsChanged = fi.IsChanged()
			ents[i] = ent
		}
	}
	return ents
}

type noSource struct {
	filename string
}

func (ns noSource) Open(ctx context.Context) (io.ReadCloser, error) {
	return nil, fmt.Errorf("no source for %s", ns.filename)
}

func (ns noSource) String() string {
	return fmt.Sprintf("noSource:%s", ns.filename)
}

type noDataSource struct{}

func (noDataSource) Source(_ context.Context, d digest.Digest, fname string) digest.Source {
	return noSource{fname}
}

// NeedFlush returns whether the fname need to be flushed based on OutputLocal
// option. A trailing slash on fname marks a directory output and is preserved
// (via OutputLocalKey) so OutputLocal can decide it as a unit and the key matches
// what the graph classifier pre-computed.
func (hfs *HashFS) NeedFlush(ctx context.Context, workspaceRoot, fname string) bool {
	return hfs.opt.OutputLocal(ctx, OutputLocalKey(workspaceRoot, fname))
}

// expandFlushDirs expands each declared directory target (a path with a
// trailing slash) into the directory plus all its descendants, so flushing a
// directory target materializes its whole tree to disk (flushDir alone only
// creates the directory node).
//
// Only trailing-slash paths are expanded. A path that resolves to a directory
// but was declared as a plain file output (e.g. a legacy "copy" of a directory
// tree) is flushed as-is: its descendants stay in hashfs and are not written to
// local disk, preserving build-without-the-bytes for those outputs.
func (hfs *HashFS) expandFlushDirs(ctx context.Context, workspaceRoot string, files []string) []string {
	var expanded []string
	// Dedup: a duplicate path would block the Flush loop on an already-drained
	// e.lready channel (and can trigger a redundant second flush).
	seen := make(map[string]bool)
	add := func(p string) {
		if seen[p] {
			return
		}
		seen[p] = true
		expanded = append(expanded, p)
	}
	// Walk the in-memory hashfs tree, not fs.WalkDir over FileSystem: the
	// directory being flushed may not exist on local disk yet, so WalkDir's
	// initial stat would fail to recognize it and never descend.
	var walk func(rel string)
	walk = func(rel string) {
		if seen[rel] {
			// Guards against unbounded recursion if the in-memory tree ever
			// presents a cycle, and skips redundant re-walks.
			return
		}
		add(rel)
		dents, err := hfs.ReadDir(ctx, workspaceRoot, rel)
		if err != nil {
			clog.Warningf(ctx, "expand flush dir %s: %v", rel, err)
			return
		}
		for _, de := range dents {
			child := filepath.ToSlash(filepath.Join(rel, de.Name()))
			if de.IsDir() {
				walk(child)
			} else {
				add(child)
			}
		}
	}
	for _, file := range files {
		if !strings.HasSuffix(file, "/") {
			// Not a declared directory target. Flush as-is, even if it happens
			// to resolve to a directory on disk.
			add(file)
			continue
		}
		dir := strings.TrimSuffix(file, "/")
		fname := makeFullpath(workspaceRoot, dir)
		e, _, _, ok := hfs.directory.lookup(ctx, fname)
		if !ok || !e.isDirectory() {
			add(dir)
			continue
		}
		walk(dir)
	}
	// Returning expanded (not files) also dedups a caller's duplicate paths
	// when no directory was expanded.
	return expanded
}

// flushedDirEntry pairs a materialized directory with its entry so Flush can
// re-pin the directory's mtime after all of its members are written.
type flushedDirEntry struct {
	fname string
	e     *entry
}

// Flush flushes cached information for files under workspaceRoot to local disk.
func (hfs *HashFS) Flush(ctx context.Context, workspaceRoot string, files []string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ctx, span := trace.NewSpan(ctx, "flush")
	defer span.Close(nil)
	files = hfs.expandFlushDirs(ctx, workspaceRoot, files)
	// errgroup.WithContext cancels its derived ctx once eg.Wait returns; keep
	// the pre-errgroup ctx for the post-flush directory mtime re-pin below.
	flushCtx := ctx
	eg, ctx := errgroup.WithContext(ctx)
	var localEntries []UpdateEntry
	var flushedDirs []flushedDirEntry
	for _, file := range files {
		fname := makeFullpath(workspaceRoot, file)
		e, _, _, ok := hfs.directory.lookup(ctx, fname)
		if !ok {
			// If it doesn't exist in memory, just use local disk as is.
			continue
		}
		if e.isDirectory() {
			// flushDir pins this directory's mtime, but writing members into
			// it afterward re-bumps it on disk; record it for the re-pin below.
			flushedDirs = append(flushedDirs, flushedDirEntry{fname: fname, e: e})
		}
		select {
		case need := <-e.lready:
			if !need {
				// need=false means file is already downloaded,
				// or entry was constructed from local disk.
				if log.V(1) {
					clog.Infof(ctx, "flush %s local ready", fname)
				}
				e.mu.Lock()
				if hfs.opt.CartFS != nil && !e.d.IsZero() {
					localEntries = append(localEntries, UpdateEntry{
						Name: file,
						Entry: &merkletree.Entry{
							Name:         file,
							Data:         digest.NewData(e.src, e.d),
							IsExecutable: e.mode&0111 != 0,
						},
						// TODO: set other properties in cartfs?
					})
				}
				if e.mtimeUpdated && !e.isSymlink() {
					// mtime was updated after entry sets mtime from the local disk.
					// Don't update mtime for symlink,
					// since os.Chtimes updates the mtime of target
					// and it makes the target invalidated
					// in .siso_fs_state since mtime doesn't match.
					err := hfs.OS.Chtimes(ctx, fname, time.Time{}, e.mtime)
					if errors.Is(err, fs.ErrNotExist) {
						e.mu.Unlock()
						return fmt.Errorf("flush %s local-ready: %w", fname, err)
					}
					clog.Infof(ctx, "flush %s local ready mtime update: %v", fname, err)
					if err == nil {
						e.mtimeUpdated = false
					}
				}
				err := e.err
				e.mu.Unlock()
				if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotRegular) {
					clog.Warningf(ctx, "flush %s local-ready: %v", fname, err)
					continue
				}
				if err != nil {
					return fmt.Errorf("flush %s local-ready: %w", fname, err)
				}
				continue
			}
		case <-ctx.Done():
			return fmt.Errorf("flush wait local-ready %s: %w", fname, context.Cause(ctx))
		}
		hfs.digester.compute(ctx, fname, e)
		ctx, done, err := FlushSemaphore.WaitAcquire(ctx)
		if err != nil {
			// flush failed, so may need to flush again.
			select {
			case e.lready <- true:
			default:
			}
			return fmt.Errorf("flush semaphore %s: %w", fname, err)
		}
		eg.Go(func() (err error) {
			defer func() { done(err) }()
			err = e.flush(ctx, fname, hfs.OS, max(e.d.FetchTimeout(), hfs.opt.MinFlushTimeout))
			// flush should not fail with cas not found error.
			// but if it failed, current recorded digest should
			// be wrong, so should delete from the hashfs.
			if code := status.Code(err); code == codes.NotFound {
				clog.Warningf(ctx, "flush failed. delete %s from hashfs: %v", fname, err)
				hfs.directory.delete(ctx, fname)
			}
			return err
		})
	}
	if hfs.opt.CartFS != nil {
		hfs.cartfsRegister(ctx, workspaceRoot, localEntries, cartfsutil.UrgencyImmediate)
	}
	if err := eg.Wait(); err != nil {
		return err
	}
	// flushDir pins each directory's mtime to its recorded value, but writing
	// members into a directory re-bumps it on disk afterward. Re-pin every
	// flushed directory now that all members are written, so it stays
	// consistent with .siso_fs_state and isn't invalidated on reload. This
	// mirrors the file mtime pin in flushRegularFile.
	for _, d := range flushedDirs {
		mtime := d.e.getMtime()
		if err := hfs.OS.Chtimes(flushCtx, d.fname, time.Time{}, mtime); err != nil {
			clog.Warningf(flushCtx, "flush re-pin dir mtime %s: %v", d.fname, err)
		}
	}
	return nil
}

// Refresh refreshes cached file entries.
func (hfs *HashFS) Refresh(ctx context.Context) error {
	defer trace.Begin(ctx, "hashfs.Refresh").End()
	// TODO: optimize?
	state := hfs.State(ctx)
	// reset loaded as it reset entry data.
	hfs.loaded.Store(false)
	hfs.directory = &directory{isRoot: true}
	// The tree is rebuilt from state, so any memoized directory-input
	// expansion or effective mtime is detached from it; drop both and their gates.
	hfs.dirInputCache.Clear()
	hfs.dirInputCached.Store(false)
	hfs.dirMtimeCache.Clear()
	hfs.dirMtimeCached.Store(false)
	err := hfs.SetState(ctx, state)
	werr := hfs.WaitReady(ctx)
	if err != nil {
		return err
	}
	return werr
}

// FileInfo implements https://pkg.go.dev/io/fs#FileInfo.
type FileInfo struct {
	root  string
	fname string
	e     *entry
	fis   []FileInfo
}

func (fi FileInfo) Path() string {
	return makeFullpath(fi.root, fi.fname)
}

// Name is a base name of the file.
func (fi FileInfo) Name() string {
	return filepath.Base(fi.fname)
}

// Size is a size of the file.
func (fi FileInfo) Size() int64 {
	return fi.e.size
}

// Mode is a file mode of the file.
func (fi FileInfo) Mode() fs.FileMode {
	return fi.e.mode
}

// ModTime is a modification time of the file.
func (fi FileInfo) ModTime() time.Time {
	return fi.e.getMtime()
}

// UpdatedTime is a update time of the file.
// Usually it is the same with ModTime, but may differ for restat=1.
func (fi FileInfo) UpdatedTime() time.Time {
	return fi.e.getUpdatedTime()
}

// IsChanged returns true if file has been changed in the session.
func (fi FileInfo) IsChanged() bool {
	fi.e.mu.RLock()
	defer fi.e.mu.RUnlock()
	return fi.e.isChanged
}

// IsMissingChecked returns true if file has been checked existence
// for ForgetMissings.
func (fi FileInfo) IsMissingChecked() bool {
	fi.e.mu.RLock()
	defer fi.e.mu.RUnlock()
	return fi.e.isMissingChecked
}

// IsDir returns true if it is the directory.
func (fi FileInfo) IsDir() bool {
	return fi.e.mode.IsDir()
}

// Sys returns merkletree Entry of the file.
// For local file, digest may not be calculated yet.
// Use Entries to get correct merkletree.Entry.
func (fi FileInfo) Sys() any {
	d := fi.e.digest()
	return merkletree.Entry{
		Name:         fi.Path(),
		Data:         digest.NewData(fi.e.src, d),
		IsExecutable: fi.e.mode&0111 != 0,
		Target:       fi.e.target,
	}
}

// CmdHash returns a cmdhash that created the file.
func (fi FileInfo) CmdHash() []byte {
	return fi.e.cmdhash
}

// EdgeHash returns a edgehash that created the file.
func (fi FileInfo) EdgeHash() []byte {
	return fi.e.edgehash
}

// Action returns a digest of action that created the file.
func (fi FileInfo) Action() digest.Digest {
	return fi.e.action
}

// Target returns a symlink target of the file, or empty if it is not symlink.
func (fi FileInfo) Target() string {
	return fi.e.target
}

// Symlinks returns a symlink's FileInfo to resolve the file.
func (fi FileInfo) Symlinks() []FileInfo {
	return fi.fis
}

// DirEntry implements https://pkg.go.dev/io/fs#DirEntry.
type DirEntry struct {
	fi FileInfo
}

// Name is a base name in the directory.
func (de DirEntry) Name() string {
	return de.fi.Name()
}

// IsDir returns true if it is a directory.
func (de DirEntry) IsDir() bool {
	return de.fi.IsDir()
}

// Type returns a file type.
func (de DirEntry) Type() fs.FileMode {
	return de.fi.Mode().Type()
}

// Info returns a FileInfo.
func (de DirEntry) Info() (fs.FileInfo, error) {
	return de.fi, nil
}

// waitUntilModTime ensures mtime is past timestamp
// for clock stepback by NTP.
func waitUntilModTime(ctx context.Context, fullname string, mtime time.Time) error {
	now := time.Now()
	if !mtime.After(now) {
		return nil
	}
	if mtime.Sub(now) > 5*time.Second {
		return fmt.Errorf("future mtime on %s: mtime=%s now=%s", fullname, mtime, now)
	}
	// report error as it implies that broken time synchronization
	// so unreliable build.
	clog.Errorf(ctx, "waiting for future mtime on %s: mtime=%s now=%s", fullname, mtime, now)
	started := now
	for time.Since(started) < 5*time.Second {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(min(5*time.Second, mtime.Sub(now))):
		}
		now = time.Now()
		if !mtime.After(now) {
			clog.Warningf(ctx, "future mtime corrected for %s in %s", fullname, time.Since(started))
			return nil
		}
	}
	return fmt.Errorf("future mtime on %s: mtime=%s now=%s %s", fullname, mtime, started, now)
}
