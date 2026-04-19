// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package osfs provides OS Filesystem access.
package osfs

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/xattr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/iometrics"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/runtimex"
	"go.chromium.org/build/siso/sync/semaphore"
)

// LstatSemaphore is a semaphore to control concurrent lstat,
// to protect from thread exhaustion. b/365856347
var LstatSemaphore = semaphore.New("osfs-lstat", runtimex.NumCPU()*2)

const writeBufSize = 96 * 1024

var bufWriterPool = sync.Pool{
	New: func() any {
		return bufio.NewWriterSize(nil, writeBufSize)
	},
}

// defaultDigestXattr is default xattr for digest. http://shortn/_8GHggPD2vw
const defaultDigestXattr = "google.digest.sha256"

// OSFS provides OS Filesystem access.
// It counts metrics by iometrics.
// It would be an interface to communicate local filesystem server,
// in addition to local filesystem.
type OSFS struct {
	*iometrics.IOMetrics

	digestXattrName string
	onCog           bool

	// xattrDisabled is set once the filesystem is observed to have no
	// useful digest xattr (typically a local ext4 dev workstation where
	// every lgetxattr for google.digest.sha256 returns ENODATA).
	// Subsequent FileDigestFromXattr calls short-circuit without the
	// syscall. See xattrFailureStreak for the disable trigger.
	xattrDisabled atomic.Bool
	// xattrFailureStreak counts consecutive failing FileDigestFromXattr
	// probes. A successful probe resets it to 0. When it crosses
	// xattrDisableThreshold, xattrDisabled is set for the rest of the
	// process lifetime.
	xattrFailureStreak atomic.Int64
}

// xattrDisableThreshold is the number of consecutive failing xattr
// probes after which OSFS stops probing. Tuned for a clean split
// between xattr-everywhere filesystems (cog, artfs: streak stays at 0)
// and xattr-nowhere filesystems (ext4 without pre-digest: streak hits
// the threshold quickly, further probes short-circuit).
const xattrDisableThreshold = 100

// Option is an option for osfs.
type Option struct {
	// DigestXattrName is xattr name for digest. When it is set, try to retrieve digest from the xattr.
	DigestXattrName string

	// OnCog indicates the exec root is on the Cog filesystem.
	// Enables a stat-before-utimes workaround for b/356987531.
	OnCog bool
}

func (o *Option) RegisterFlags(flagSet *flag.FlagSet) {
	var xattrname string
	if xattr.XATTR_SUPPORTED {
		xattrname = defaultDigestXattr
	}
	flagSet.StringVar(&o.DigestXattrName, "fs_digest_xattr", xattrname, "xatr for sha256 digest")
}

// New creates new OSFS.
func New(ctx context.Context, name string, opt Option) *OSFS {
	if !xattr.XATTR_SUPPORTED {
		opt.DigestXattrName = ""
	}
	if opt.DigestXattrName != "" {
		clog.Infof(ctx, "use xattr %s for file digest", opt.DigestXattrName)
	}
	return &OSFS{
		IOMetrics:       iometrics.New(name),
		digestXattrName: opt.DigestXattrName,
		onCog:           opt.OnCog,
	}
}

func logSlow(ctx context.Context, name string, dur time.Duration, err error) {
	buf := make([]byte, 4*1024)
	n := runtime.Stack(buf, false)
	clog.Warningf(ctx, "slow op %s: %s %v\n%s", name, dur, err, buf[:n])
}

// Chmod changes the mode of the named file to mode.
func (ofs *OSFS) Chmod(ctx context.Context, name string, mode fs.FileMode) error {
	started := time.Now()
	err := os.Chmod(name, mode)
	ofs.OpsDone(err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, name, dur, err)
	}
	return err
}

// Chtimes changes the access and modification times of the named file.
func (ofs *OSFS) Chtimes(ctx context.Context, name string, atime, mtime time.Time) error {
	started := time.Now()
	if ofs.onCog {
		// workaround for cog utimes bug. b/356987531
		_, _ = os.Stat(name)
	}

	err := os.Chtimes(name, atime, mtime)
	ofs.OpsDone(err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, name, dur, err)
	}
	return err
}

// AsFileSource asserts digest.Source value holds FileSource type,
// and return bool whether it holds or not.
func (*OSFS) AsFileSource(ds digest.Source) (FileSource, bool) {
	s, ok := ds.(FileSource)
	return s, ok
}

// FileSource creates new FileSource for name.
// For FileDigestFromXattr, if size is non-negative, it will be used.
// If size is negative, it will check file info.
func (ofs *OSFS) FileSource(name string, size int64) FileSource {
	return FileSource{Fname: name, size: size, fs: ofs}
}

// Lstat returns a FileInfo describing the named file.
func (ofs *OSFS) Lstat(ctx context.Context, fname string) (fs.FileInfo, error) {
	started := time.Now()
	var fi fs.FileInfo
	err := LstatSemaphore.Do(ctx, func(ctx context.Context) error {
		var err error
		fi, err = os.Lstat(fname)
		return err
	})
	ofs.OpsDone(err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, fname, dur, err)
	}
	return fi, err
}

// MkdirAll creates a directory named path, along with any necessary parents.
func (ofs *OSFS) MkdirAll(ctx context.Context, dirname string, perm fs.FileMode) error {
	started := time.Now()
	err := os.MkdirAll(dirname, perm)
	ofs.OpsDone(err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, dirname, dur, err)
	}
	return err
}

// Readlink returns the destination of the named symbolic link.
func (ofs *OSFS) Readlink(ctx context.Context, name string) (string, error) {
	started := time.Now()
	target, err := os.Readlink(name)
	ofs.OpsDone(err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, name, dur, err)
	}
	return target, err
}

// Remove removes the named file or directory.
func (ofs *OSFS) Remove(ctx context.Context, name string) error {
	started := time.Now()
	err := os.Remove(name)
	ofs.OpsDone(err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, name, dur, err)
	}
	return err
}

// Rename renames oldpath to newpath.
func (ofs *OSFS) Rename(ctx context.Context, oldpath, newpath string) error {
	started := time.Now()
	err := os.Rename(oldpath, newpath)
	ofs.OpsDone(err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, newpath, dur, err)
	}
	return err
}

// Symlink creates newname as a symbolic link to oldname.
func (ofs *OSFS) Symlink(ctx context.Context, oldname, newname string) error {
	started := time.Now()
	err := os.Symlink(oldname, newname)
	ofs.OpsDone(err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, newname, dur, err)
	}
	return err
}

// WriteFile writes data to the named file, creating it if necessary.
func (ofs *OSFS) WriteFile(ctx context.Context, name string, data []byte, perm fs.FileMode) error {
	started := time.Now()
	err := writeFile(name, data, perm)
	ofs.WriteDone(len(data), err)
	if dur := time.Since(started); dur > 1*time.Minute {
		logSlow(ctx, name, dur, err)
	}
	return err
}

type measuringReader struct {
	r io.Reader

	mu    sync.Mutex
	ops   int64
	bytes int64
	dur   time.Duration
}

func (r *measuringReader) Read(buf []byte) (int, error) {
	start := time.Now()
	n, err := r.r.Read(buf)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops++
	r.bytes += int64(n)
	r.dur += time.Since(start)
	return n, err
}

func (r *measuringReader) opsPerSec() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dur == 0 {
		return 0
	}
	return float64(r.ops) / r.dur.Seconds()
}

func (r *measuringReader) bytesPerSec() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dur == 0 {
		return 0
	}
	return float64(r.bytes) / r.dur.Seconds()
}

func (r *measuringReader) stats() (int64, int64, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ops, r.bytes, r.dur
}

type measuringWriter struct {
	w     io.Writer
	ops   int64
	bytes int64
	dur   time.Duration
}

func (w *measuringWriter) Write(buf []byte) (int, error) {
	start := time.Now()
	n, err := w.w.Write(buf)
	w.ops++
	w.bytes += int64(n)
	w.dur += time.Since(start)
	return n, err
}

func (w *measuringWriter) opsPerSec() float64 {
	if w.dur == 0 {
		return 0
	}
	return float64(w.ops) / w.dur.Seconds()
}

func (w *measuringWriter) bytesPerSec() float64 {
	if w.dur == 0 {
		return 0
	}
	return float64(w.bytes) / w.dur.Seconds()
}

// directDownloader is implemented by digest sources that know their
// size up front and can write the decompressed bytes into a
// caller-provided buffer. When available, WriteDigestData routes the
// download through writeViaMmap so the destination file's pages serve
// as the decompression buffer, avoiding a size-of-blob heap
// allocation.
type directDownloader interface {
	Size() int64
	DownloadTo(ctx context.Context, dst []byte) ([]byte, error)
}

// WriteDigestData writes digest source into the named file.
func (ofs *OSFS) WriteDigestData(ctx context.Context, name string, src digest.Source, perm fs.FileMode, timeout time.Duration) error {
	started := time.Now()
	var n int64
	if dd, ok := src.(directDownloader); ok && perm&0100 == 0 && writeViaMmapSupported() {
		size := dd.Size()
		err := writeViaMmap(name, perm, size, func(dst []byte) ([]byte, error) {
			return dd.DownloadTo(ctx, dst)
		})
		if err == nil {
			n = size
		}
		ofs.WriteDone(int(n), err)
		if dur := time.Since(started); dur > 1*time.Minute {
			logSlow(ctx, name, dur, err)
		}
		return err
	}
	var rd measuringReader
	var wr measuringWriter
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(context.Canceled)
	go func() {
		// watchdog for reader.
		// if no operations in timeout, abort the operations.
		var prevOps, prevBytes int64
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(timeout):
			}
			ops, bytes, dur := rd.stats()
			if prevOps == ops || prevBytes == bytes {
				cancel(status.Errorf(codes.Aborted, "no ops in %s: ops=%d bytes=%d dur=%s %s", timeout, ops, bytes, dur, time.Since(started)))
				return
			}
			prevOps = ops
			prevBytes = bytes
		}
	}()
	err := func() error {
		r, err := src.Open(ctx)
		if err != nil {
			return err
		}
		defer r.Close()
		rd.r = r
		w, err := openForWrite(name, perm)
		if err != nil {
			return err
		}
		wr.w = w
		// for standard-pd, Write IOPS per GiB is 1.5 and Throughput
		// per GiB (MiBps) is 0.12.
		// If it uses max IOPS, we can write at most 0.12*1024/1.5 =
		// 81.3KB per IOPS.
		// Use 96KB buffer to reduce IOPS.
		bufw := bufWriterPool.Get().(*bufio.Writer)
		bufw.Reset(&wr)
		n, err = io.Copy(bufw, &rd)
		if err != nil {
			err = fmt.Errorf("failed to call io.Copy, read %d bytes in %s: %w", n, time.Since(started), err)
		}
		berr := bufw.Flush()
		if err == nil {
			err = berr
		}
		bufw.Reset(nil)
		bufWriterPool.Put(bufw)
		cerr := w.Close()
		if err == nil {
			err = cerr
		}
		return err
	}()
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	ofs.WriteDone(int(n), err)
	if dur := time.Since(started); dur > 1*time.Minute {
		name = fmt.Sprintf("%s r:%.02fop/s %.02fb/s w:%.02fop/s %.02fb/s", name, rd.opsPerSec(), rd.bytesPerSec(), wr.opsPerSec(), wr.bytesPerSec())
		logSlow(ctx, name, dur, err)
	}
	return err
}

// FileDigestFromXattr returns file's digest via xattr if possible.
func (ofs *OSFS) FileDigestFromXattr(ctx context.Context, name string, size int64) (digest.Digest, error) {
	if ofs.digestXattrName == "" || ofs.xattrDisabled.Load() {
		return digest.Digest{}, errors.ErrUnsupported
	}
	d, err := xattr.LGet(name, ofs.digestXattrName)
	ofs.OpsDone(err)
	if err != nil {
		// Auto-disable on persistent failure. One early failure does not
		// prove the filesystem has no xattrs (just this file might not
		// carry one); cross a threshold of consecutive failures before
		// giving up for the rest of the process.
		if ofs.xattrFailureStreak.Add(1) == xattrDisableThreshold {
			if ofs.xattrDisabled.CompareAndSwap(false, true) {
				clog.Infof(ctx, "disable xattr digest probe after %d consecutive failures (last: %v)", xattrDisableThreshold, err)
			}
		}
		return digest.Digest{}, err
	}
	ofs.xattrFailureStreak.Store(0)
	if size < 0 {
		fi, err := os.Lstat(name)
		ofs.OpsDone(err)
		size = fi.Size()
	}
	return digest.Digest{
		Hash:      string(d),
		SizeBytes: size,
	}, nil
}

// FileSource is a file source.
type FileSource struct {
	Fname string
	size  int64
	fs    *OSFS
}

// IsLocal indicates FileSource is local file source.
func (FileSource) IsLocal() {}

// Open opens the named file for reading.
func (fsc FileSource) Open(ctx context.Context) (io.ReadCloser, error) {
	r, err := os.Open(fsc.Fname)
	return &file{ctx: ctx, file: r, started: time.Now(), fs: fsc.fs}, err
}

func (fsc FileSource) String() string {
	return fmt.Sprintf("file://%s", fsc.Fname)
}

// FileDigestFromXattr returns file's digest via xattr if possible.
func (fsc FileSource) FileDigestFromXattr(ctx context.Context) (digest.Digest, error) {
	return fsc.fs.FileDigestFromXattr(ctx, fsc.Fname, fsc.size)
}

// mmapDigestThreshold is the file size at which MmapDigest prefers mmap
// over the read+sha256 path. Below this, mmap setup (open, fstat, mmap,
// munmap) does not amortize against the small number of read syscalls
// the read path would issue. 128 KiB is roughly the break-even size on
// Linux ext4, slightly favoring mmap to surface the macOS 15 per-vnode
// serialization win for any file read by multiple actions concurrently.
const mmapDigestThreshold = 128 * 1024

// errMmapTooSmall signals the file is below mmapDigestThreshold, so the
// caller should fall back to the read+sha256 path.
var errMmapTooSmall = errors.New("osfs: file too small for mmap digest")

// MmapPath opens path, mmaps PROT_READ|MAP_PRIVATE the first size bytes,
// and returns the mapped slice with a closer that munmaps and closes the
// file. Caller must invoke closer when done with the slice.
//
// Returns an error for size <= 0 (mmap rejects zero-length mappings) and
// errors.ErrUnsupported on platforms without mmap. Caller should fall
// back to a regular read on either.
func MmapPath(path string, size int64) ([]byte, func() error, error) {
	if size <= 0 {
		return nil, nil, fmt.Errorf("mmap %s: empty file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	data, err := mmapRead(int(f.Fd()), size)
	if err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("mmap %s: %w", path, err)
	}
	closer := func() error {
		uerr := munmap(data)
		cerr := f.Close()
		if uerr != nil {
			return uerr
		}
		return cerr
	}
	return data, closer, nil
}

// MmapDigest computes the file's sha256 by mmap'ing its contents and
// hashing the mapped region. Returns errMmapTooSmall when the file is
// below mmapDigestThreshold so the caller can fall back to read.
//
// Avoids the kernel-to-user buffer copy of the read+sha256 path and,
// on macOS 15+, sidesteps the per-vnode read serialization that
// otherwise sequentializes concurrent readers of the same file.
//
// The cached fsc.size gates the threshold check before any syscall, so
// small files cost zero extra work. The actual mmap size always comes
// from a fresh fstat after open, since fsc.size may be stale and a
// short mmap would produce a wrong digest while an over-long mmap
// would SIGBUS past EOF.
func (fsc FileSource) MmapDigest(ctx context.Context) (digest.Digest, error) {
	if fsc.size >= 0 && fsc.size < mmapDigestThreshold {
		return digest.Digest{}, errMmapTooSmall
	}
	f, err := os.Open(fsc.Fname)
	if err != nil {
		return digest.Digest{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return digest.Digest{}, err
	}
	size := fi.Size()
	if size < mmapDigestThreshold {
		return digest.Digest{}, errMmapTooSmall
	}
	data, err := mmapRead(int(f.Fd()), size)
	if err != nil {
		return digest.Digest{}, fmt.Errorf("mmap %s: %w", fsc.Fname, err)
	}
	h := sha256.Sum256(data)
	if uerr := munmap(data); uerr != nil {
		return digest.Digest{}, fmt.Errorf("munmap %s: %w", fsc.Fname, uerr)
	}
	fsc.fs.ReadDone(int(size), nil)
	return digest.Digest{
		Hash:      hex.EncodeToString(h[:]),
		SizeBytes: size,
	}, nil
}

type file struct {
	ctx     context.Context
	file    *os.File
	started time.Time
	fs      *OSFS
	n       int
}

func (f *file) Read(buf []byte) (int, error) {
	n, err := f.file.Read(buf)
	f.n += n
	RecordRead(n)
	return n, err
}

func (f *file) Close() error {
	name := f.file.Name()
	err := f.file.Close()
	f.fs.ReadDone(f.n, err)
	if dur := time.Since(f.started); dur > 1*time.Minute {
		logSlow(f.ctx, name, dur, err)
	}
	return err
}
