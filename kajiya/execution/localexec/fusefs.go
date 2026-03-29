// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/execution/model"
)

// fuseOwner holds the UID/GID that all FUSE inodes report as their owner.
// This must be the UID/GID of the process that runs Kajiya, so that the
// values are valid inside nsjail's user namespace (which maps only this
// UID/GID). If the inodes report UID/GID 0, overlayfs copy-up fails with
// EOVERFLOW because notify_change() rejects UIDs that are unmapped in the
// mount's user namespace.
var fuseOwner = fuse.Owner{
	Uid: uint32(os.Getuid()),
	Gid: uint32(os.Getgid()),
}

// CASRoot is the root node of the FUSE filesystem that serves CAS files.
// It dynamically presents per-action sandbox subtrees. Each sandbox is
// registered as a persistent inode child, with the entire input tree built
// from persistent inodes at registration time.
type CASRoot struct {
	fs.Inode
	mu        sync.Mutex
	sandboxes map[string]*fs.Inode
	fdPool    fdPool

	// fileInodes caches persistent inodes for CAS files, keyed by CAS path.
	// dirInodes caches persistent inodes for directories, keyed by REAPI
	// directory digest. Sharing inodes across sandboxes means the kernel's
	// page cache, dentry cache, readdir cache, and passthrough backing ID
	// are all shared — accesses in one sandbox warm caches for all others.
	fileInodes sync.Map // map[string]*fs.Inode (CAS path -> file inode)
	dirInodes  sync.Map // map[string]*fs.Inode (digest hash -> dir subtree inode)
}

// fdPool caches open file descriptors for CAS files. Since CAS files are
// immutable, a single master fd can be dup'd for each Open call, avoiding
// the path-lookup overhead of repeated opens.
type fdPool struct {
	fds sync.Map // map[string]int (CAS path -> master fd)
}

func (p *fdPool) acquire(casPath string) (int, error) {
	if v, ok := p.fds.Load(casPath); ok {
		dupFd, err := syscall.Dup(v.(int))
		if err == nil {
			return dupFd, nil
		}
		// Master fd was closed or invalid; fall through to open a new one.
		p.fds.Delete(casPath)
	}
	masterFd, err := syscall.Open(casPath, syscall.O_RDONLY, 0)
	if err != nil {
		return -1, err
	}
	// Use LoadOrStore to avoid leaking the fd if another goroutine
	// raced us and stored its own master fd first.
	if actual, loaded := p.fds.LoadOrStore(casPath, masterFd); loaded {
		syscall.Close(masterFd)
		masterFd = actual.(int)
	}
	// Dup for the caller; the master stays in the pool.
	dupFd, err := syscall.Dup(masterFd)
	if err != nil {
		return -1, err
	}
	return dupFd, nil
}

func (p *fdPool) close() {
	p.fds.Range(func(key, value any) bool {
		syscall.Close(value.(int))
		p.fds.Delete(key)
		return true
	})
}

var _ = (fs.NodeGetattrer)((*CASRoot)(nil))

func (r *CASRoot) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = 0755
	out.Owner = fuseOwner
	return 0
}

// RegisterSandbox creates a virtual directory tree under the FUSE mount
// for the given InputTrie. File contents are served directly from CAS on
// demand. Returns the on-disk path within the FUSE mount to use as the
// overlayfs lower directory.
func (r *CASRoot) RegisterSandbox(sandboxID string, trie *model.DirectoryTrie, cas *blobstore.ContentAddressableStorage, fuseMountpoint string, recorder *AccessRecorder) (string, error) {
	ctx := context.Background()

	// Map from trie path to inode for building the tree.
	inodes := map[string]*fs.Inode{}

	var sandboxInode *fs.Inode
	var walkErr error

	trie.Root().Walk(func(k []byte, dir *model.KajiyaDirectory) bool {
		triePath := string(k) // e.g. "" for root, "src/" for a child.
		trieDir := strings.TrimSuffix(triePath, "/")

		if sandboxInode == nil {
			// The sandbox root is always per-sandbox (unique sandbox ID).
			sandboxInode = r.EmbeddedInode().NewPersistentInode(ctx, &casDir{
				attr: dirAttr(dir),
			}, fs.StableAttr{Mode: syscall.S_IFDIR})
			inodes[triePath] = sandboxInode
		}

		dirInode, ok := inodes[triePath]
		if !ok {
			walkErr = fmt.Errorf("parent inode not found for path %q", triePath)
			return true
		}

		// Check if we already have a cached inode subtree for this directory
		// digest. If so, reuse it: all files, symlinks, and subdirectories
		// are already children of the cached inode, so we only need to wire
		// up the inodes map for the trie walk.
		// When tracing is enabled, skip the cache: cached subtrees contain
		// shared file inodes without recorders, so we must build fresh
		// per-sandbox inodes to capture file opens.
		digestKey := dir.Digest.Hash
		if recorder == nil && digestKey != "" && dirInode != sandboxInode {
			if cached, ok := r.dirInodes.Load(digestKey); ok {
				cachedInode := cached.(*fs.Inode)

				// The placeholder inode was added as a child of its parent
				// during the parent's subdir loop. Replace it with the
				// cached inode. The path is "parent/name/" so we derive
				// the child name from the last path component.
				childName := path.Base(trieDir)
				parentKey := path.Dir(trieDir)
				if parentKey == "." {
					// The parent of a root child such as "src/" is the
					// empty root key, not path.Dir's "." sentinel.
					parentKey = ""
				} else {
					parentKey += "/"
				}
				parentInode, ok := inodes[parentKey]
				if !ok {
					walkErr = fmt.Errorf("parent inode not found for cached path %q (parent %q)", triePath, parentKey)
					return true
				}
				parentInode.AddChild(childName, cachedInode, true)

				inodes[triePath] = cachedInode
				dirInode = cachedInode

				// Wire up subdirectory entries in the inodes map so the
				// trie walk can find children when it visits them next.
				for _, sd := range dir.Dirs {
					childKey := path.Join(trieDir, sd) + "/"
					if child := dirInode.GetChild(sd); child != nil {
						inodes[childKey] = child
					}
				}

				return false
			}
		}

		// Update attrs if the inode was pre-created by a parent's Dirs list
		// with default attributes.
		if dirOps, ok := dirInode.Operations().(*casDir); ok {
			dirOps.attr = dirAttr(dir)
		}

		// Add files. When tracing is disabled, reuse shared inodes so the
		// kernel's page cache and passthrough backing ID are shared across
		// actions. When tracing is enabled, create per-sandbox inodes so
		// each carries the recorder and input-root-relative path.
		for _, f := range dir.Files {
			casPath := cas.Path(f.Digest)
			if recorder != nil {
				fileInode := dirInode.NewPersistentInode(ctx, &casFile{
					pool:      &r.fdPool,
					casPath:   casPath,
					recorder:  recorder,
					inputPath: path.Join(trieDir, f.Name),
					attr: fuse.Attr{
						Mode:      uint32(f.UnixMode),
						Size:      uint64(f.Digest.Size),
						Owner:     fuseOwner,
						Mtime:     uint64(f.Mtime.Unix()),
						Mtimensec: uint32(f.Mtime.Nanosecond()),
					},
				}, fs.StableAttr{Mode: syscall.S_IFREG})
				dirInode.AddChild(f.Name, fileInode, true)
			} else {
				newInode := dirInode.NewPersistentInode(ctx, &casFile{
					pool:    &r.fdPool,
					casPath: casPath,
					attr: fuse.Attr{
						Mode:      uint32(f.UnixMode),
						Size:      uint64(f.Digest.Size),
						Owner:     fuseOwner,
						Mtime:     uint64(f.Mtime.Unix()),
						Mtimensec: uint32(f.Mtime.Nanosecond()),
					},
				}, fs.StableAttr{Mode: syscall.S_IFREG})
				// Use LoadOrStore to avoid a TOCTOU race: if another
				// goroutine already cached an inode for this CAS path,
				// reuse it so the kernel shares page cache and passthrough
				// backing ID across sandboxes.
				actual, _ := r.fileInodes.LoadOrStore(casPath, newInode)
				dirInode.AddChild(f.Name, actual.(*fs.Inode), true)
			}
		}

		// Add symlinks.
		for _, sl := range dir.Symlinks {
			slInode := dirInode.NewPersistentInode(ctx, &casSymlink{
				target: sl.Target,
			}, fs.StableAttr{Mode: syscall.S_IFLNK})
			dirInode.AddChild(sl.Name, slInode, true)
		}

		// Create subdirectory inodes. Their attributes will be updated when
		// the trie walk visits them (parent directories are always visited
		// before children due to lexicographic ordering with trailing slashes).
		// Reuse existing children from shared inodes (via dirInodes cache).
		for _, sd := range dir.Dirs {
			childKey := path.Join(trieDir, sd) + "/"
			if existing := dirInode.GetChild(sd); existing != nil {
				inodes[childKey] = existing
			} else {
				childInode := dirInode.NewPersistentInode(ctx, &casDir{}, fs.StableAttr{Mode: syscall.S_IFDIR})
				dirInode.AddChild(sd, childInode, true)
				inodes[childKey] = childInode
			}
		}

		// Cache this directory subtree for reuse by future sandboxes.
		// When tracing, don't cache: the subtree contains per-sandbox
		// file inodes with recorders that must not be reused.
		if recorder == nil && digestKey != "" && dirInode != sandboxInode {
			r.dirInodes.Store(digestKey, dirInode)
		}

		return false
	})

	if walkErr != nil {
		return "", walkErr
	}

	if sandboxInode == nil {
		return "", fmt.Errorf("empty input trie")
	}

	// Only hold the lock for the final attachment to the root inode and
	// map update. The subtree construction above is lock-free because each
	// sandbox operates on its own independent inode subtree.
	r.mu.Lock()
	r.EmbeddedInode().AddChild(sandboxID, sandboxInode, true)
	r.sandboxes[sandboxID] = sandboxInode
	r.mu.Unlock()

	return filepath.Join(fuseMountpoint, sandboxID), nil
}

// UnregisterSandbox removes the virtual directory tree for the given sandbox.
func (r *CASRoot) UnregisterSandbox(sandboxID string) {
	r.mu.Lock()
	if _, ok := r.sandboxes[sandboxID]; ok {
		r.EmbeddedInode().RmChild(sandboxID)
		delete(r.sandboxes, sandboxID)
	}
	r.mu.Unlock()

	// Only the sandbox root is detached. The shared directory and file
	// subtrees remain alive in dirInodes/fileInodes for reuse by other
	// sandboxes. The sandbox root inode becomes unreachable and will be
	// reclaimed by go-fuse when its kernel lookup count drops to zero.
}

// Close releases resources held by the CASRoot. Must be called before unmount.
func (r *CASRoot) Close() {
	r.fdPool.close()
}

func dirAttr(dir *model.KajiyaDirectory) fuse.Attr {
	// Always include write permission for all users. The FUSE filesystem
	// serves as the lower layer of an overlayfs, so all writes are redirected
	// to the upper layer. Without write permission on lower-layer directories,
	// the kernel denies file creation before overlayfs can redirect the write.
	attr := fuse.Attr{
		Mode:  uint32(dir.UnixMode) | 0222,
		Owner: fuseOwner,
	}
	if !dir.Mtime.IsZero() {
		attr.Mtime = uint64(dir.Mtime.Unix())
		attr.Mtimensec = uint32(dir.Mtime.Nanosecond())
	}
	return attr
}

// casDir is a virtual directory node in the FUSE filesystem.
type casDir struct {
	fs.Inode
	attr fuse.Attr
}

var _ = (fs.NodeGetattrer)((*casDir)(nil))

func (d *casDir) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr = d.attr
	return 0
}

// casFile is a virtual file node backed by a CAS blob. File contents are
// served on demand by opening the CAS file and reading via writev.
type casFile struct {
	fs.Inode
	pool    *fdPool
	casPath string
	attr    fuse.Attr
	// When non-nil, Open calls are recorded for input tracing.
	recorder  *AccessRecorder
	inputPath string // path relative to input root, e.g. "src/hello.cc"
}

var _ = (fs.NodeGetattrer)((*casFile)(nil))
var _ = (fs.NodeOpener)((*casFile)(nil))

func (f *casFile) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr = f.attr
	return 0
}

func (f *casFile) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if f.recorder != nil {
		f.recorder.Record(f.inputPath)
	}
	fd, err := f.pool.acquire(f.casPath)
	if err != nil {
		return nil, 0, fs.ToErrno(err)
	}
	// FOPEN_KEEP_CACHE tells the kernel to keep the page cache between opens.
	// CAS files are immutable, so this is always safe and avoids re-reading
	// files that are shared across actions.
	return &casFileHandle{fd: fd}, fuse.FOPEN_KEEP_CACHE, 0
}

// casFileHandle wraps a raw file descriptor for zero-copy reads from CAS.
type casFileHandle struct {
	fd int
}

var _ = (fs.FileReader)((*casFileHandle)(nil))
var _ = (fs.FileReleaser)((*casFileHandle)(nil))
var _ = (fs.FilePassthroughFder)((*casFileHandle)(nil))

func (fh *casFileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	return fuse.ReadResultFd(uintptr(fh.fd), off, len(dest)), 0
}

// PassthroughFd returns the CAS file descriptor so the kernel can read
// directly from the backing file, bypassing FUSE userspace entirely.
// Requires Linux 6.9+ with FUSE_PASSTHROUGH support. On older kernels
// the kernel ignores this and falls back to the Read method above.
func (fh *casFileHandle) PassthroughFd() (int, bool) {
	return fh.fd, true
}

func (fh *casFileHandle) Release(ctx context.Context) syscall.Errno {
	syscall.Close(fh.fd)
	return 0
}

// casSymlink is a virtual symlink node.
type casSymlink struct {
	fs.Inode
	target string
}

var _ = (fs.NodeReadlinker)((*casSymlink)(nil))
var _ = (fs.NodeGetattrer)((*casSymlink)(nil))

func (s *casSymlink) Readlink(ctx context.Context) ([]byte, syscall.Errno) {
	return []byte(s.target), 0
}

func (s *casSymlink) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = 0777
	out.Owner = fuseOwner
	return 0
}

// hasCapSysAdmin reports whether the current process has CAP_SYS_ADMIN in
// its effective capability set (in the init user namespace).
func hasCapSysAdmin() bool {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if after, ok := strings.CutPrefix(line, "CapEff:\t"); ok {
			hex := after
			var bits uint64
			if _, err := fmt.Sscanf(hex, "%x", &bits); err != nil {
				return false
			}
			const capSysAdmin = 21
			return bits&(1<<capSysAdmin) != 0
		}
	}
	return false
}

// MountCASFS mounts the CAS-backed FUSE filesystem at the given mountpoint.
// The returned server must be unmounted via server.Unmount() on shutdown.
func MountCASFS(mountpoint string) (*CASRoot, *fuse.Server, error) {
	root := &CASRoot{
		sandboxes: make(map[string]*fs.Inode),
	}

	// CAS files are immutable and the directory tree is static per-sandbox,
	// so we use very long cache timeouts to avoid unnecessary kernel→userspace
	// round-trips for re-validating entries and attributes.
	cacheTimeout := time.Hour
	opts := &fs.Options{
		AttrTimeout:     &cacheTimeout,
		EntryTimeout:    &cacheTimeout,
		NegativeTimeout: &cacheTimeout,
		MountOptions: fuse.MountOptions{
			FsName: "kajiya-cas",
			Name:   "kajiya",
			// DirectMount uses syscall.Mount instead of the fusermount
			// helper, avoiding the overhead of spawning a subprocess.
			DirectMount: true,
			// Symlinks in CAS are immutable, so the kernel can cache
			// Readlink results indefinitely.
			EnableSymlinkCaching: true,
			// The FUSE layer has no extended attributes. Returning ENOSYS
			// once tells the kernel to skip all future xattr queries,
			// which avoids round-trips from overlayfs checking for
			// user.overlay.opaque on lower-layer directories.
			DisableXAttrs: true,
			// Disable the splice zero-copy optimization for FUSE reads.
			// Each splice operation allocates two kernel pipe buffers
			// (~1 MiB each); under heavy parallel reads the cumulative
			// pipe memory exceeds the per-user soft limit
			// (pipe-user-pages-soft, typically 64 MiB), causing
			// "fcntl: operation not permitted" errors. The writev
			// fallback is negligibly slower for a build system.
			DisableSplice: true,
			// Use 1 MiB buffers to reduce kernel-userspace round-trips
			// for large file reads.
			MaxWrite:     1 << 20,
			MaxReadAhead: 1 << 20,
			// Allow the kernel to queue more async I/O requests (readahead,
			// async reads) before blocking. The default of 12 is far too low
			// for parallel build actions.
			MaxBackground: 512,
		},
		NullPermissions: true,
	}

	server, err := fs.Mount(mountpoint, root, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("mount CAS FUSE filesystem: %w", err)
	}

	if server.KernelSettings().Flags64()&fuse.CAP_PASSTHROUGH == 0 {
		slog.Warn("FUSE passthrough not available; kernel too old",
			"hint", "requires Linux 6.9+ for direct kernel I/O bypass")
	} else if !hasCapSysAdmin() {
		slog.Warn("FUSE passthrough not available; missing CAP_SYS_ADMIN",
			"hint", "grant via: sudo setcap cap_sys_admin=ep <binary>")
	} else {
		slog.Info("FUSE passthrough enabled; file reads bypass userspace")
	}

	return root, server, nil
}
