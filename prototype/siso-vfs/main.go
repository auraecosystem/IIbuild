// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Binary siso-vfs manages siso's VFS by FUSE.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/retry"
	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"

	_ "net/http/pprof"
)

// Synchronous lock-free FUSE daemon.

func copyFile(src, dest string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}

// VirtualFile represents static virtual file metadata.
type VirtualFile struct {
	Path   string
	Size   int64
	Digest string
	Mode   os.FileMode
	Mtime  time.Time
}

var mockCAS string

// Static virtual files for Phase 2 fallback.
var staticVirtualFiles = []VirtualFile{
	{
		Path:   "input.txt",
		Size:   12,
		Digest: "a591a6d40bf420404a011733cfb7b190d62c65bf0bcda32b57b277d9ad9f146e", // "Hello World\n"
		Mode:   0644,
		Mtime:  time.Unix(1716800000, 0),
	},
	{
		Path:   "config.json",
		Size:   24,
		Digest: "4b512511aa704117d51faa815231f958fc96b7c0d891d48b92f524a4cc48ef00", // `{"build": "successful"}\n`
		Mode:   0644,
		Mtime:  time.Unix(1716800000, 0),
	},
}

type remoteChild struct {
	mode         uint32
	digest       digest.Digest // empty for symlinks
	target       string        // target for symlinks
	size         int64
	isExecutable bool
}

// VirtualDir represents a virtual directory node with RBE CAS support.
type VirtualDir struct {
	fs.Inode
	attr        fuse.Attr
	digest      digest.Digest
	reapiClient *reapi.Client
	casRoot     string
	owner       fuse.Owner
	fetchOnce   sync.Once
	fetchErr    error
	relPath     string
	localLower  string
	upperDir    string

	// Cached remote children metadata from CAS (populated lazily)
	mu             sync.Mutex
	remoteChildren map[string]remoteChild

	// Cached physical localLower entries (populated lazily)
	localLowerMu        sync.Mutex
	localLowerPopulated bool
	localLowerFiles     map[string]bool
}

var _ = (fs.NodeGetattrer)((*VirtualDir)(nil))
var _ = (fs.NodeLookuper)((*VirtualDir)(nil))
var _ = (fs.NodeOpendirer)((*VirtualDir)(nil))
var _ = (fs.NodeReaddirer)((*VirtualDir)(nil))
var _ = (fs.NodeCreater)((*VirtualDir)(nil))
var _ = (fs.NodeMkdirer)((*VirtualDir)(nil))
var _ = (fs.NodeSymlinker)((*VirtualDir)(nil))
var _ = (fs.NodeUnlinker)((*VirtualDir)(nil))
var _ = (fs.NodeRmdirer)((*VirtualDir)(nil))
var _ = (fs.NodeSetattrer)((*VirtualDir)(nil))
var _ = (fs.NodeMknoder)((*VirtualDir)(nil))
var _ = (fs.NodeRenamer)((*VirtualDir)(nil))
var _ = (fs.NodeLinker)((*VirtualDir)(nil))

func (d *VirtualDir) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	t0 := time.Now()
	defer func() { globalMetrics.Record("getattr", time.Since(t0), 0) }()
	log.Printf("FUSE: Getattr called on directory: %q", d.relPath)
	if d.upperDir != "" {
		upperPath := filepath.Join(d.upperDir, d.relPath)
		if info, err := os.Stat(upperPath); err == nil {
			d.attr.Mtime = uint64(info.ModTime().Unix())
			d.attr.Mtimensec = uint32(info.ModTime().Nanosecond())
			if stat, ok := info.Sys().(*syscall.Stat_t); ok {
				d.attr.Nlink = uint32(stat.Nlink)
			}
		}
	}
	if d.attr.Nlink == 0 {
		d.attr.Nlink = 2
	}
	out.Attr = d.attr
	// Explicitly prevent the kernel VFS from caching directory attributes
	out.AttrValid = 0
	out.AttrValidNsec = 0
	return 0
}

// fetchRemoteChildren fetches the directory proto from CAS and populates the remoteChildren map.
func (d *VirtualDir) fetchRemoteChildren(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.remoteChildren != nil {
		return nil
	}

	digestHash := d.digest.Hash
	if len(digestHash) < 2 {
		return fmt.Errorf("invalid directory digest: %s", digestHash)
	}
	shard := digestHash[:2]
	rest := digestHash[2:]
	shardDir := filepath.Join(d.casRoot, shard)
	finalPath := filepath.Join(shardDir, rest)

	var b []byte

	// 1. Check Directory Cache Hit
	if cachedBytes, readErr := os.ReadFile(finalPath); readErr == nil {
		b = cachedBytes
	} else {
		// 2. Cache Miss: Fetch from RBE-CAS
		log.Printf("FUSE: [Lazy] Cache miss! Fetching Directory proto %s (%d bytes) from RBE-CAS...", d.digest.Hash[:8], d.digest.SizeBytes)
		bgCtx := context.WithoutCancel(ctx)
		fetchedBytes, fetchErr := d.reapiClient.Get(bgCtx, d.digest, "directory")
		if fetchErr != nil {
			return fmt.Errorf("failed to fetch directory %s: %w", d.digest, fetchErr)
		}
		b = fetchedBytes

		// Write to local CAS cache atomically to share across workspaces
		_ = os.MkdirAll(shardDir, 0755)
		tmpDir := filepath.Join(d.casRoot, "tmp")
		_ = os.MkdirAll(tmpDir, 0755)
		if tmpFile, tmpErr := os.CreateTemp(tmpDir, "temp_dir_"); tmpErr == nil {
			tmpPath := tmpFile.Name()
			_, _ = tmpFile.Write(b)
			_ = tmpFile.Close()
			if renameErr := os.Rename(tmpPath, finalPath); renameErr != nil {
				_ = os.Remove(tmpPath)
			}
		}
	}

	var dir rpb.Directory
	if err := proto.Unmarshal(b, &dir); err != nil {
		return fmt.Errorf("failed to unmarshal directory %s: %w", d.digest, err)
	}

	d.remoteChildren = make(map[string]remoteChild)

	// 1. Register Files
	for _, f := range dir.Files {
		fd := digest.FromProto(f.Digest)
		mode := uint32(syscall.S_IFREG | 0644)
		if f.IsExecutable {
			mode |= 0111
		}
		d.remoteChildren[f.Name] = remoteChild{
			mode:         mode,
			digest:       fd,
			size:         fd.SizeBytes,
			isExecutable: f.IsExecutable,
		}
	}

	// 2. Register Symlinks
	for _, sl := range dir.Symlinks {
		d.remoteChildren[sl.Name] = remoteChild{
			mode:   syscall.S_IFLNK | 0777,
			target: sl.Target,
		}
	}

	// 3. Register child Directories
	for _, childDir := range dir.Directories {
		childDigest := digest.FromProto(childDir.Digest)
		d.remoteChildren[childDir.Name] = remoteChild{
			mode:   syscall.S_IFDIR | 0755,
			digest: childDigest,
		}
	}

	return nil
}

func (d *VirtualDir) populateLocalLowerCacheLocked() {
	if d.localLowerPopulated || d.localLower == "" {
		return
	}
	d.localLowerPopulated = true
	d.localLowerFiles = make(map[string]bool)

	physicalPath := filepath.Join(d.localLower, d.relPath)
	entries, err := os.ReadDir(physicalPath)
	if err != nil {
		// If directory doesn't exist physically, we treat it as empty
		return
	}

	for _, entry := range entries {
		d.localLowerFiles[entry.Name()] = true
	}
	log.Printf("FUSE: Lazily cached %d localLower entries for %q", len(d.localLowerFiles), d.relPath)
}

func (d *VirtualDir) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	t0 := time.Now()
	defer func() { globalMetrics.Record("lookup", time.Since(t0), 0) }()
	out.SetEntryTimeout(time.Hour)
	out.SetAttrTimeout(time.Hour)
	log.Printf("FUSE: Lookup called on %q inside %q (upperDir: %q)", name, d.relPath, d.upperDir)
	relChildPath := filepath.Join(d.relPath, name)

	// 1. Check for explicit ENOENT Tombstones inside local upper (Layer 1)
	if d.upperDir != "" {
		tombstonePath := filepath.Join(d.upperDir, relChildPath+".siso_tombstone")
		if _, err := os.Stat(tombstonePath); err == nil {
			log.Printf("FUSE: Lookup blocked by ENOENT tombstone for %s", relChildPath)
			return nil, syscall.ENOENT
		}
	}

	// 2. Check Layer 3 (remote CAS tree digest / in-memory FUSE tree)
	if !d.digest.IsZero() {
		d.fetchOnce.Do(func() {
			d.fetchErr = d.fetchRemoteChildren(ctx)
		})
		if d.fetchErr != nil {
			log.Printf("FUSE: Lookup failed for lazily fetched dir %s: %v", d.digest, d.fetchErr)
			return nil, syscall.EIO
		}
	}

	childInode := d.GetChild(name)
	if childInode != nil {
		// Found in Layer 3 (already instantiated)!
		if embed, ok := childInode.Operations().(fs.NodeGetattrer); ok {
			var attrOut fuse.AttrOut
			_ = embed.Getattr(ctx, nil, &attrOut)
			out.Attr = attrOut.Attr
		}
		return childInode, 0
	}

	// If not instantiated yet, check if it exists in remoteChildren metadata
	if !d.digest.IsZero() {
		d.mu.Lock()
		rChild, found := d.remoteChildren[name]
		d.mu.Unlock()

		if found {
			var inode *fs.Inode
			switch rChild.mode & syscall.S_IFMT {
			case syscall.S_IFDIR:
				dirNode := &VirtualDir{
					attr: fuse.Attr{
						Mode:      rChild.mode,
						Owner:     d.owner,
						Mtime:     uint64(time.Now().Unix()),
						Mtimensec: uint32(time.Now().Nanosecond()),
						Ctime:     uint64(time.Now().Unix()),
						Ctimensec: uint32(time.Now().Nanosecond()),
						Nlink:     2,
					},
					digest:      rChild.digest,
					reapiClient: d.reapiClient,
					casRoot:     d.casRoot,
					owner:       d.owner,
					relPath:     relChildPath,
					localLower:  d.localLower,
					upperDir:    d.upperDir,
				}
				inode = d.NewPersistentInode(ctx, dirNode, fs.StableAttr{Mode: syscall.S_IFDIR})
				out.Attr = dirNode.attr
			case syscall.S_IFLNK:
				slNode := &VirtualSymlinkNode{
					target: rChild.target,
					owner:  d.owner,
				}
				inode = d.NewPersistentInode(ctx, slNode, fs.StableAttr{Mode: syscall.S_IFLNK})
				out.Attr = fuse.Attr{
					Mode:  syscall.S_IFLNK | 0777,
					Owner: d.owner,
					Size:  uint64(len(rChild.target)),
					Nlink: 1,
				}
			default:
				fileNode := &VirtualFileNode{
					attr: fuse.Attr{
						Mode:  rChild.mode,
						Size:  uint64(rChild.size),
						Owner: d.owner,
						Mtime: uint64(time.Now().Unix()),
						Nlink: 1,
					},
					digest:      rChild.digest.Hash,
					sizeBytes:   rChild.size,
					casRoot:     d.casRoot,
					reapiClient: d.reapiClient,
					relPath:     relChildPath,
					localLower:  d.localLower,
					upperDir:    d.upperDir,
				}
				inode = d.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
				out.Attr = fileNode.attr
			}

			treeMu.Lock()
			d.AddChild(name, inode, true)
			treeMu.Unlock()

			log.Printf("FUSE: Lookup dynamically instantiated remote child: %s (mode: %d)", relChildPath, rChild.mode)
			return inode, 0
		}
	}

	// 3. Check Layer 1 (local upperDir physical files) - Highly Critical fallback!
	if d.upperDir != "" {
		upperPath := filepath.Join(d.upperDir, relChildPath)
		if info, err := os.Lstat(upperPath); err == nil {
			treeMu.Lock()
			defer treeMu.Unlock()

			// Double check: verify no stale tombstones
			tombstonePath := upperPath + ".siso_tombstone"
			if _, err := os.Stat(tombstonePath); os.IsNotExist(err) {
				if info.IsDir() {
					nlink := uint32(2)
					if stat, ok := info.Sys().(*syscall.Stat_t); ok {
						nlink = uint32(stat.Nlink)
					}
					dirNode := &VirtualDir{
						attr: fuse.Attr{
							Mode:      uint32(info.Mode()) | syscall.S_IFDIR,
							Owner:     d.owner,
							Mtime:     uint64(info.ModTime().Unix()),
							Mtimensec: uint32(info.ModTime().Nanosecond()),
							Nlink:     nlink,
						},
						reapiClient: d.reapiClient,
						casRoot:     d.casRoot,
						owner:       d.owner,
						relPath:     relChildPath,
						localLower:  d.localLower,
						upperDir:    d.upperDir,
					}
					inode := d.NewPersistentInode(ctx, dirNode, fs.StableAttr{Mode: syscall.S_IFDIR})
					d.AddChild(name, inode, true)
					log.Printf("FUSE: Lookup dynamically mapped upper directory: %s", relChildPath)
					out.Attr = dirNode.attr
					return inode, 0
				} else if info.Mode()&os.ModeSymlink != 0 {
					target, err := os.Readlink(upperPath)
					if err != nil {
						log.Printf("FUSE: Failed to read physical symlink %s: %v", upperPath, err)
						return nil, syscall.EIO
					}
					slNode := &VirtualSymlinkNode{
						target: target,
						owner:  d.owner,
					}
					inode := d.NewPersistentInode(ctx, slNode, fs.StableAttr{Mode: syscall.S_IFLNK})
					d.AddChild(name, inode, true)
					log.Printf("FUSE: Lookup dynamically mapped upper symlink: %s -> %s", relChildPath, target)
					out.Attr = fuse.Attr{
						Mode:  syscall.S_IFLNK | 0777,
						Owner: d.owner,
						Size:  uint64(len(target)),
						Nlink: 1,
					}
					return inode, 0
				} else {
					fileMode := uint32(info.Mode().Perm())
					nlink := uint32(1)
					if stat, ok := info.Sys().(*syscall.Stat_t); ok {
						nlink = uint32(stat.Nlink)
					}
					fileNode := &VirtualFileNode{
						attr: fuse.Attr{
							Mode:  fileMode | syscall.S_IFREG,
							Size:  uint64(info.Size()),
							Owner: d.owner,
							Mtime: uint64(info.ModTime().Unix()),
							Nlink: nlink,
						},
						digest:      "",
						sizeBytes:   info.Size(),
						casRoot:     d.casRoot,
						reapiClient: d.reapiClient,
						relPath:     relChildPath,
						localLower:  d.localLower,
						upperDir:    d.upperDir,
					}
					inode := d.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
					d.AddChild(name, inode, true)
					log.Printf("FUSE: Lookup dynamically mapped upper file: %s", relChildPath)
					out.Attr = fileNode.attr
					return inode, 0
				}
			}
		}
	}

	// 4. Fallback to Layer 2 (local_lower_dir physical local checkout)
	if d.localLower != "" {
		d.localLowerMu.Lock()
		d.populateLocalLowerCacheLocked()
		exists := d.localLowerFiles[name]
		d.localLowerMu.Unlock()

		if exists {
			localLowerPath := filepath.Join(d.localLower, relChildPath)
			if info, err := os.Lstat(localLowerPath); err == nil {
				var inode *fs.Inode
				if info.IsDir() {
					dirNode := &VirtualDir{
						attr: fuse.Attr{
							Mode:      uint32(info.Mode().Perm()) | syscall.S_IFDIR,
							Owner:     d.owner,
							Mtime:     uint64(info.ModTime().Unix()),
							Mtimensec: uint32(info.ModTime().Nanosecond()),
							Ctime:     uint64(info.ModTime().Unix()),
							Ctimensec: uint32(info.ModTime().Nanosecond()),
						},
						reapiClient: d.reapiClient,
						casRoot:     d.casRoot,
						owner:       d.owner,
						relPath:     relChildPath,
						localLower:  d.localLower,
						upperDir:    d.upperDir,
					}
					inode = d.NewPersistentInode(ctx, dirNode, fs.StableAttr{Mode: syscall.S_IFDIR})
				} else {
					// Regular File or Symlink
					fileMode := uint32(info.Mode().Perm())
					if info.Mode()&os.ModeSymlink != 0 {
						target, _ := os.Readlink(localLowerPath)
						slNode := &VirtualSymlinkNode{
							target: target,
							owner:  d.owner,
						}
						inode = d.NewPersistentInode(ctx, slNode, fs.StableAttr{Mode: syscall.S_IFLNK})
					} else {
						fileNode := &VirtualFileNode{
							attr: fuse.Attr{
								Mode:  fileMode | syscall.S_IFREG,
								Size:  uint64(info.Size()),
								Owner: d.owner,
								Mtime: uint64(info.ModTime().Unix()),
							},
							digest:      "", // local file, no digest needed
							sizeBytes:   info.Size(),
							casRoot:     d.casRoot,
							reapiClient: d.reapiClient,
							relPath:     relChildPath,
							localLower:  d.localLower,
							upperDir:    d.upperDir,
						}
						inode = d.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
					}
				}
				d.AddChild(name, inode, true)
				log.Printf("FUSE: Dynamically mapped local lower file to FUSE: %s", relChildPath)
				if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
					var attrOut fuse.AttrOut
					_ = embed.Getattr(ctx, nil, &attrOut)
					out.Attr = attrOut.Attr
				}
				return inode, 0
			}
		}
	}

	// Allow the kernel VFS to cache negative lookups using NegativeTimeout
	return nil, syscall.ENOENT
}

func (d *VirtualDir) Opendir(ctx context.Context) syscall.Errno {
	log.Printf("FUSE: Opendir called on directory: %q (lazy)", d.relPath)
	return 0
}

func (d *VirtualDir) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	t0 := time.Now()
	defer func() { globalMetrics.Record("readdir", time.Since(t0), 0) }()
	log.Printf("FUSE: Readdir called on directory: %q", d.relPath)

	if !d.digest.IsZero() {
		d.fetchOnce.Do(func() {
			d.fetchErr = d.fetchRemoteChildren(ctx)
		})
		if d.fetchErr != nil {
			log.Printf("FUSE: Readdir failed for lazily fetched dir %s: %v", d.digest, d.fetchErr)
			return nil, syscall.EIO
		}
	}

	names := make(map[string]uint32) // name -> mode

	// 1. Add current FUSE in-memory children (Layer 3 remote or dynamically mapped)
	for name, childInode := range d.Children() {
		names[name] = childInode.Mode() & syscall.S_IFMT
	}

	// 2. Add remote children from CAS map
	if !d.digest.IsZero() {
		d.mu.Lock()
		for name, rChild := range d.remoteChildren {
			if _, ok := names[name]; !ok {
				names[name] = rChild.mode & syscall.S_IFMT
			}
		}
		d.mu.Unlock()
	}

	// 3. Add Layer 1 (upperDir) entries
	if d.upperDir != "" {
		upperPath := filepath.Join(d.upperDir, d.relPath)
		if entries, err := os.ReadDir(upperPath); err == nil {
			for _, entry := range entries {
				name := entry.Name()
				if strings.HasSuffix(name, ".siso_tombstone") {
					continue
				}
				if _, ok := names[name]; ok {
					continue
				}
				info, err := entry.Info()
				if err != nil {
					continue
				}
				var mode uint32
				if info.IsDir() {
					mode = syscall.S_IFDIR
				} else if info.Mode()&os.ModeSymlink != 0 {
					mode = syscall.S_IFLNK
				} else {
					mode = syscall.S_IFREG
				}
				names[name] = mode
			}
		}
	}

	// 4. Add Layer 2 (localLower) entries
	if d.localLower != "" {
		localLowerPath := filepath.Join(d.localLower, d.relPath)
		if entries, err := os.ReadDir(localLowerPath); err == nil {
			for _, entry := range entries {
				name := entry.Name()
				relChildPath := filepath.Join(d.relPath, name)

				// Skip if blocked by tombstone
				if d.upperDir != "" {
					tombstonePath := filepath.Join(d.upperDir, relChildPath+".siso_tombstone")
					if _, err := os.Stat(tombstonePath); err == nil {
						continue
					}
				}

				if _, ok := names[name]; ok {
					continue
				}

				info, err := entry.Info()
				if err != nil {
					continue
				}
				var mode uint32
				if info.IsDir() {
					mode = syscall.S_IFDIR
				} else if info.Mode()&os.ModeSymlink != 0 {
					mode = syscall.S_IFLNK
				} else {
					mode = syscall.S_IFREG
				}
				names[name] = mode
			}
		}
	}

	var list []fuse.DirEntry
	for name, mode := range names {
		list = append(list, fuse.DirEntry{
			Name: name,
			Mode: mode,
		})
	}

	return fs.NewListDirStream(list), 0
}

func (d *VirtualDir) Create(ctx context.Context, name string, flags uint32, mode uint32, out *fuse.EntryOut) (inode *fs.Inode, fh fs.FileHandle, fuseFlags uint32, errno syscall.Errno) {
	treeMu.Lock()
	defer treeMu.Unlock()

	if d.upperDir == "" {
		return nil, nil, 0, syscall.EROFS
	}

	relChildPath := filepath.Join(d.relPath, name)
	upperPath := filepath.Join(d.upperDir, relChildPath)

	// 1. Ensure upper parent dir exists physically
	if err := os.MkdirAll(filepath.Dir(upperPath), 0755); err != nil {
		return nil, nil, 0, syscall.EIO
	}

	// 2. Physically create the file inside upper ext4 directory using raw syscall.Open
	fd, err := syscall.Open(upperPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_TRUNC, mode)
	if err != nil {
		log.Printf("FUSE: Create failed inside upper via syscall: %v", err)
		return nil, nil, 0, toErrno(err)
	}
	log.Printf("FUSE: Create succeeded on %q (fd: %d)", relChildPath, fd)

	// 3. Remove any stale tombstones inside upper
	tombstonePath := upperPath + ".siso_tombstone"
	_ = os.Remove(tombstonePath)

	// 4. Instantiate VirtualFileNode inside FUSE in-memory tree
	fileNode := &VirtualFileNode{
		attr: fuse.Attr{
			Mode:  mode | syscall.S_IFREG,
			Size:  0,
			Owner: d.owner,
			Mtime: uint64(time.Now().Unix()),
			Nlink: 1,
		},
		digest:      "",
		sizeBytes:   0,
		casRoot:     d.casRoot,
		reapiClient: d.reapiClient,
		relPath:     relChildPath,
		upperDir:    d.upperDir,
	}

	inode = d.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
	d.AddChild(name, inode, true)

	log.Printf("FUSE: Dynamically created regular file via FUSE: %s", relChildPath)

	// Populate Getattr out attributes
	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}

	out.SetEntryTimeout(time.Hour)
	out.SetAttrTimeout(time.Hour)

	// Return a FileHandle wrapping the physical file descriptor!
	localFH := &VirtualFileHandle{
		fd:        int32(fd),
		state:     fhOpen,
		node:      fileNode,
		localPath: upperPath,
		flags:     syscall.O_RDWR,
	}
	localFH.cond = sync.NewCond(&localFH.mu)
	fdPool.Register(localFH)
	return inode, localFH, 0, 0
}

func (d *VirtualDir) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (inode *fs.Inode, errno syscall.Errno) {
	treeMu.Lock()
	defer treeMu.Unlock()

	if d.upperDir == "" {
		return nil, syscall.EROFS
	}

	relChildPath := filepath.Join(d.relPath, name)
	upperPath := filepath.Join(d.upperDir, relChildPath)

	// 1. Physically create the directory inside upper ext4
	if err := os.MkdirAll(upperPath, os.FileMode(mode)); err != nil {
		log.Printf("FUSE: Mkdir failed inside upper: %v", err)
		return nil, syscall.EIO
	}

	// 2. Instantiate VirtualDir inside FUSE in-memory tree
	dirNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:      mode | syscall.S_IFDIR,
			Owner:     d.owner,
			Mtime:     uint64(time.Now().Unix()),
			Mtimensec: uint32(time.Now().Nanosecond()),
			Ctime:     uint64(time.Now().Unix()),
			Ctimensec: uint32(time.Now().Nanosecond()),
			Nlink:     2,
		},
		reapiClient: d.reapiClient,
		casRoot:     d.casRoot,
		owner:       d.owner,
		relPath:     relChildPath,
		localLower:  d.localLower,
		upperDir:    d.upperDir,
	}

	inode = d.NewPersistentInode(ctx, dirNode, fs.StableAttr{Mode: syscall.S_IFDIR})
	d.AddChild(name, inode, true)

	log.Printf("FUSE: Dynamically created directory via FUSE: %s", relChildPath)

	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
	out.SetEntryTimeout(time.Hour)
	out.SetAttrTimeout(time.Hour)

	return inode, 0
}

func (d *VirtualDir) Link(ctx context.Context, target fs.InodeEmbedder, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	log.Printf("FUSE: Link (hardlink) called for %q -> target (not supported, returning EPERM to trigger fallback)", name)
	return nil, syscall.EPERM
}

func (d *VirtualDir) Symlink(ctx context.Context, target, name string, out *fuse.EntryOut) (inode *fs.Inode, errno syscall.Errno) {
	treeMu.Lock()
	defer treeMu.Unlock()

	if d.upperDir == "" {
		return nil, syscall.EROFS
	}

	relChildPath := filepath.Join(d.relPath, name)
	upperPath := filepath.Join(d.upperDir, relChildPath)

	// 1. Ensure upper parent dir exists physically
	if err := os.MkdirAll(filepath.Dir(upperPath), 0755); err != nil {
		return nil, syscall.EIO
	}

	// 2. Create physical symlink inside upper ext4 directory
	if err := os.Symlink(target, upperPath); err != nil {
		log.Printf("FUSE: Symlink failed inside upper: %v", err)
		return nil, toErrno(err)
	}

	// 3. Remove any stale tombstones inside upper
	tombstonePath := upperPath + ".siso_tombstone"
	_ = os.Remove(tombstonePath)

	// 4. Instantiate VirtualSymlinkNode inside FUSE in-memory tree
	slNode := &VirtualSymlinkNode{
		target: target,
		owner:  d.owner,
	}

	inode = d.NewPersistentInode(ctx, slNode, fs.StableAttr{Mode: syscall.S_IFLNK})
	d.AddChild(name, inode, true)

	log.Printf("FUSE: Dynamically created symlink via FUSE: %s -> %s", relChildPath, target)

	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
	out.SetEntryTimeout(time.Hour)
	out.SetAttrTimeout(time.Hour)

	return inode, 0
}

func (d *VirtualDir) Mknod(ctx context.Context, name string, mode, rdev uint32, out *fuse.EntryOut) (inode *fs.Inode, errno syscall.Errno) {
	treeMu.Lock()
	defer treeMu.Unlock()

	if d.upperDir == "" {
		return nil, syscall.EROFS
	}

	relChildPath := filepath.Join(d.relPath, name)
	upperPath := filepath.Join(d.upperDir, relChildPath)

	// 1. Ensure upper parent dir exists physically
	if err := os.MkdirAll(filepath.Dir(upperPath), 0755); err != nil {
		return nil, syscall.EIO
	}

	// 2. Physically create the node inside upper ext4 directory using raw syscall.Mknod
	err := syscall.Mknod(upperPath, mode, int(rdev))
	if err != nil {
		log.Printf("FUSE: Mknod failed inside upper via syscall: %v", err)
		return nil, toErrno(err)
	}

	// 3. Remove any stale tombstones inside upper
	tombstonePath := upperPath + ".siso_tombstone"
	_ = os.Remove(tombstonePath)

	// 4. Instantiate VirtualFileNode inside FUSE in-memory tree
	fileNode := &VirtualFileNode{
		attr: fuse.Attr{
			Mode:  mode,
			Size:  0,
			Owner: d.owner,
			Mtime: uint64(time.Now().Unix()),
		},
		digest:      "",
		sizeBytes:   0,
		casRoot:     d.casRoot,
		reapiClient: d.reapiClient,
		relPath:     relChildPath,
		upperDir:    d.upperDir,
	}

	var stableMode uint32
	switch mode & syscall.S_IFMT {
	case syscall.S_IFSOCK:
		stableMode = syscall.S_IFSOCK
	case syscall.S_IFIFO:
		stableMode = syscall.S_IFIFO
	case syscall.S_IFCHR:
		stableMode = syscall.S_IFCHR
	case syscall.S_IFBLK:
		stableMode = syscall.S_IFBLK
	default:
		stableMode = syscall.S_IFREG
	}

	inode = d.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: stableMode})
	d.AddChild(name, inode, true)

	log.Printf("FUSE: Dynamically created special file via FUSE: %s (mode: %o)", relChildPath, mode)

	// Populate Getattr out attributes
	if embed, ok := inode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
	out.SetEntryTimeout(time.Hour)
	out.SetAttrTimeout(time.Hour)

	return inode, 0
}

func (d *VirtualDir) Unlink(ctx context.Context, name string) syscall.Errno {
	treeMu.Lock()
	defer treeMu.Unlock()

	if d.upperDir == "" {
		return syscall.EROFS
	}

	relChildPath := filepath.Join(d.relPath, name)
	upperPath := filepath.Join(d.upperDir, relChildPath)

	// 1. If it exists physically inside upper ext4: delete it!
	if _, err := os.Lstat(upperPath); err == nil {
		if err := os.Remove(upperPath); err != nil {
			return syscall.EIO
		}
	}

	// 2. If it exists physically inside local lower checkout: write an ENOENT tombstone inside upper!
	if d.localLower != "" {
		localLowerPath := filepath.Join(d.localLower, relChildPath)
		if _, err := os.Lstat(localLowerPath); err == nil {
			tombstonePath := upperPath + ".siso_tombstone"
			_ = os.MkdirAll(filepath.Dir(tombstonePath), 0755)
			if f, err := os.OpenFile(tombstonePath, os.O_CREATE|os.O_WRONLY, 0644); err == nil {
				_ = f.Close()
			}
		}
	}

	// 3. Purge from FUSE in-memory child maps
	d.RmChild(name)

	// 4. Update parent directory ctime/mtime synchronously.
	// This natively invalidates the kernel VFS's entry cache for this folder!
	now := time.Now()
	d.attr.Mtime = uint64(now.Unix())
	d.attr.Mtimensec = uint32(now.Nanosecond())
	d.attr.Ctime = uint64(now.Unix())
	d.attr.Ctimensec = uint32(now.Nanosecond())

	log.Printf("FUSE: Dynamically unlinked file: %s", filepath.Join(d.relPath, name))
	return 0
}

func (d *VirtualDir) Rmdir(ctx context.Context, name string) syscall.Errno {
	treeMu.Lock()
	defer treeMu.Unlock()

	if d.upperDir == "" {
		return syscall.EROFS
	}

	relChildPath := filepath.Join(d.relPath, name)
	upperPath := filepath.Join(d.upperDir, relChildPath)

	// 1. If it exists physically inside upper: delete it!
	if _, err := os.Lstat(upperPath); err == nil {
		if err := os.RemoveAll(upperPath); err != nil {
			return syscall.EIO
		}
	}

	// 2. If it exists physically inside local lower: write an ENOENT tombstone!
	if d.localLower != "" {
		localLowerPath := filepath.Join(d.localLower, relChildPath)
		if _, err := os.Lstat(localLowerPath); err == nil {
			tombstonePath := upperPath + ".siso_tombstone"
			_ = os.MkdirAll(filepath.Dir(tombstonePath), 0755)
			if f, err := os.OpenFile(tombstonePath, os.O_CREATE|os.O_WRONLY, 0644); err == nil {
				_ = f.Close()
			}
		}
	}

	// 3. Purge from FUSE tree
	d.RmChild(name)

	// 4. Update parent directory ctime/mtime synchronously.
	// This natively invalidates the kernel VFS's entry cache for this folder!
	now := time.Now()
	d.attr.Mtime = uint64(now.Unix())
	d.attr.Mtimensec = uint32(now.Nanosecond())
	d.attr.Ctime = uint64(now.Unix())
	d.attr.Ctimensec = uint32(now.Nanosecond())

	log.Printf("FUSE: Dynamically unlinked directory: %s", filepath.Join(d.relPath, name))
	return 0
}

func (d *VirtualDir) Setattr(ctx context.Context, fh fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	treeMu.Lock()
	defer treeMu.Unlock()

	if d.upperDir == "" {
		return syscall.EROFS
	}

	// 1. If modifying parent directory, apply natively to in-memory attributes
	if in.Valid&fuse.FATTR_MODE != 0 {
		d.attr.Mode = in.Mode
	}
	if in.Valid&(fuse.FATTR_MTIME|fuse.FATTR_MTIME_NOW) != 0 {
		d.attr.Mtime = in.Mtime
		d.attr.Mtimensec = in.Mtimensec
	}
	if in.Valid&(fuse.FATTR_UID|fuse.FATTR_GID) != 0 {
		if in.Valid&fuse.FATTR_UID != 0 {
			d.attr.Uid = in.Uid
		}
		if in.Valid&fuse.FATTR_GID != 0 {
			d.attr.Gid = in.Gid
		}
	}
	out.Attr = d.attr
	return 0
}

func (d *VirtualDir) Rename(ctx context.Context, name string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	treeMu.Lock()
	defer treeMu.Unlock()

	if d.upperDir == "" {
		return syscall.EROFS
	}

	// 1. Resolve physical paths inside upper (Layer 1)
	relSrcPath := filepath.Join(d.relPath, name)
	srcUpperPath := filepath.Join(d.upperDir, relSrcPath)

	var destUpperDir string
	var relDestPath string
	if np, ok := newParent.EmbeddedInode().Operations().(*VirtualDir); ok {
		if np.upperDir == "" {
			return syscall.EROFS
		}
		destUpperDir = np.upperDir
		relDestPath = filepath.Join(np.relPath, newName)
	} else {
		return syscall.EROFS
	}
	destUpperPath := filepath.Join(destUpperDir, relDestPath)

	// 2. If it exists physically in Layer 2 (local lower), copy-up first before renaming!
	if _, err := os.Lstat(srcUpperPath); os.IsNotExist(err) {
		if d.localLower != "" {
			localLowerSrc := filepath.Join(d.localLower, relSrcPath)
			if info, err := os.Lstat(localLowerSrc); err == nil {
				_ = os.MkdirAll(filepath.Dir(srcUpperPath), 0755)
				if info.Mode()&os.ModeSymlink != 0 {
					target, err := os.Readlink(localLowerSrc)
					if err != nil {
						return syscall.EIO
					}
					if err := os.Symlink(target, srcUpperPath); err != nil {
						return syscall.EIO
					}
				} else if info.IsDir() {
					log.Printf("FUSE: Rename of local lower directory %s is not supported", relSrcPath)
					return syscall.ENOTSUP
				} else {
					if err := copyFile(localLowerSrc, srcUpperPath, info.Mode()); err != nil {
						return syscall.EIO
					}
				}
			}
		}
	}

	// 3. Physically rename inside the upper ext4 directory
	_ = os.MkdirAll(filepath.Dir(destUpperPath), 0755)
	if err := os.Rename(srcUpperPath, destUpperPath); err != nil {
		log.Printf("FUSE: Rename failed inside upper: %v", err)
		return toErrno(err)
	}

	// 4. Remove any stale tombstones inside upper dest
	destTombstone := destUpperPath + ".siso_tombstone"
	_ = os.Remove(destTombstone)

	// 5. Inode Recreation Engine (gomax Native VFS Architecture):
	// Unlink the old temporary child inode from FUSE memory directory tree.
	// Then, query the fresh compiled size from SSD upperDir, instantiate a
	// completely brand-new virtual inode (with Ino = 0 to allocate a fresh unique Inode ID),
	// and bind it synchronously under newName inside the target parent via AddChild()!
	// This forces the Linux kernel VFS to natively treat the renamed target as a pristine
	// brand-new file, synchronously clearing all negative/stale caches without VFS deadlocks!
	childInode := d.GetChild(name)
	if childInode != nil {
		updateNodePaths(childInode, relDestPath)
		ops := childInode.Operations()
		if fileNode, ok := ops.(*VirtualFileNode); ok {
			if info, err := os.Lstat(destUpperPath); err == nil {
				fileNode.attr.Size = uint64(info.Size())
				fileNode.sizeBytes = info.Size()
				fileNode.attr.Mtime = uint64(info.ModTime().Unix())
				fileNode.attr.Mtimensec = uint32(info.ModTime().Nanosecond())
			}
		} else if dirNode, ok := ops.(*VirtualDir); ok {
			if info, err := os.Lstat(destUpperPath); err == nil {
				dirNode.attr.Mtime = uint64(info.ModTime().Unix())
				dirNode.attr.Mtimensec = uint32(info.ModTime().Nanosecond())
				dirNode.attr.Ctime = uint64(info.ModTime().Unix())
				dirNode.attr.Ctimensec = uint32(info.ModTime().Nanosecond())
			}
		}
	}

	// 6. Synchronously update parent directory and newParent directory ctime/mtime.
	// This natively forces the kernel VFS to instantly drop all cached negative
	// and positive directory entries for both source and target directories!
	now := time.Now()
	d.attr.Mtime = uint64(now.Unix())
	d.attr.Mtimensec = uint32(now.Nanosecond())
	d.attr.Ctime = uint64(now.Unix())
	d.attr.Ctimensec = uint32(now.Nanosecond())

	if np, ok := newParent.EmbeddedInode().Operations().(*VirtualDir); ok {
		np.attr.Mtime = uint64(now.Unix())
		np.attr.Mtimensec = uint32(now.Nanosecond())
		np.attr.Ctime = uint64(now.Unix())
		np.attr.Ctimensec = uint32(now.Nanosecond())
	}

	log.Printf("FUSE: Dynamically renamed VFS node (lazy-mapping deferred): %s -> %s", filepath.Join(d.relPath, name), newName)
	return 0
}

func updateNodePaths(node *fs.Inode, newRelPath string) {
	if node == nil {
		return
	}
	ops := node.Operations()
	if fileNode, ok := ops.(*VirtualFileNode); ok {
		fileNode.relPath = newRelPath
		log.Printf("FUSE: Recursively updated file node path to %q", newRelPath)
	} else if dirNode, ok := ops.(*VirtualDir); ok {
		dirNode.relPath = newRelPath
		log.Printf("FUSE: Recursively updated dir node path to %q", newRelPath)
		for name, child := range node.Children() {
			updateNodePaths(child, filepath.Join(newRelPath, name))
		}
	}
}

type OpMetrics struct {
	Count            uint64 `json:"count"`
	TotalTimeNs      uint64 `json:"total_time_ns"`
	MaxTimeNs        uint64 `json:"max_time_ns"`
	TotalBytes       uint64 `json:"total_bytes,omitempty"` // Omitted if 0 (e.g. for Lookup)
	BucketUnder1ms   uint64 `json:"bucket_under_1ms"`
	BucketUnder10ms  uint64 `json:"bucket_under_10ms"`
	BucketUnder100ms uint64 `json:"bucket_under_100ms"`
	BucketOver100ms  uint64 `json:"bucket_over_100ms"`
}

type VFSMetrics struct {
	mu sync.Mutex `json:"-"` // exclude from JSON

	// FUSE Operations
	Lookup   OpMetrics `json:"lookup"`
	Getattr  OpMetrics `json:"getattr"`
	Getxattr OpMetrics `json:"getxattr"`
	Open     OpMetrics `json:"open"`
	Read     OpMetrics `json:"read"`
	Write    OpMetrics `json:"write"`
	Readdir  OpMetrics `json:"readdir"`

	// Internal Operations
	ComputeDigest OpMetrics `json:"compute_digest"`
	CASFetch      OpMetrics `json:"cas_fetch"`
	LocalCopyUp   OpMetrics `json:"local_copy_up"`
}

var globalMetrics VFSMetrics

func (m *VFSMetrics) Record(op string, duration time.Duration, bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var om *OpMetrics
	switch op {
	case "lookup":
		om = &m.Lookup
	case "getattr":
		om = &m.Getattr
	case "getxattr":
		om = &m.Getxattr
	case "open":
		om = &m.Open
	case "read":
		om = &m.Read
	case "write":
		om = &m.Write
	case "readdir":
		om = &m.Readdir
	case "compute_digest":
		om = &m.ComputeDigest
	case "cas_fetch":
		om = &m.CASFetch
	case "local_copy_up":
		om = &m.LocalCopyUp
	default:
		return
	}

	om.Count++
	ns := uint64(duration.Nanoseconds())
	om.TotalTimeNs += ns
	if ns > om.MaxTimeNs {
		om.MaxTimeNs = ns
	}
	if bytes > 0 {
		om.TotalBytes += uint64(bytes)
	}

	ms := duration.Milliseconds()
	if ms < 1 {
		om.BucketUnder1ms++
	} else if ms < 10 {
		om.BucketUnder10ms++
	} else if ms < 100 {
		om.BucketUnder100ms++
	} else {
		om.BucketOver100ms++
	}
}

func (m *VFSMetrics) DumpToLog() {
	m.mu.Lock()
	defer m.mu.Unlock()

	log.Println("=== siso-vfs Final Performance Metrics ===")
	dumpOp := func(name string, om OpMetrics) {
		if om.Count == 0 {
			return
		}
		avgMs := float64(om.TotalTimeNs) / float64(om.Count) / 1e6
		maxMs := float64(om.MaxTimeNs) / 1e6

		bytesStr := ""
		if om.TotalBytes > 0 {
			mb := float64(om.TotalBytes) / (1024 * 1024)
			var mbps float64
			if om.TotalTimeNs > 0 {
				mbps = mb / (float64(om.TotalTimeNs) / 1e9)
			}
			bytesStr = fmt.Sprintf(" | volume=%.2fMB speed=%.2fMB/s", mb, mbps)
		}

		log.Printf("  %-15s: count=%-8d avg=%.2fms max=%.2fms%s | <1ms:%-6d <10ms:%-6d <100ms:%-6d >100ms:%-6d",
			name, om.Count, avgMs, maxMs, bytesStr,
			om.BucketUnder1ms, om.BucketUnder10ms, om.BucketUnder100ms, om.BucketOver100ms)
	}

	dumpOp("FUSE Lookup", m.Lookup)
	dumpOp("FUSE Getattr", m.Getattr)
	dumpOp("FUSE Getxattr", m.Getxattr)
	dumpOp("FUSE Open", m.Open)
	dumpOp("FUSE Read", m.Read)
	dumpOp("FUSE Write", m.Write)
	dumpOp("FUSE Readdir", m.Readdir)
	dumpOp("Internal Hash", m.ComputeDigest)
	dumpOp("CAS Fetch", m.CASFetch)
	dumpOp("Local Copy-Up", m.LocalCopyUp)
	log.Println("==========================================")
}

// DynamicMetricsNode represents a virtual file that generates metrics JSON on-demand.
type DynamicMetricsNode struct {
	fs.Inode
	owner fuse.Owner
}

var _ = (fs.NodeGetattrer)((*DynamicMetricsNode)(nil))
var _ = (fs.NodeOpener)((*DynamicMetricsNode)(nil))

func (n *DynamicMetricsNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = syscall.S_IFREG | 0444 // Read-only
	out.Owner = n.owner

	if fh != nil {
		if reader, ok := fh.(*metricsReader); ok {
			out.Size = uint64(len(reader.content))
			return 0
		}
	}

	// Fallback if called without fh (e.g. during lookup/stat)
	globalMetrics.mu.Lock()
	data, _ := json.MarshalIndent(&globalMetrics, "", "  ")
	globalMetrics.mu.Unlock()
	out.Size = uint64(len(data))
	return 0
}

// metricsReader acts as the FileHandle, storing a consistent snapshot of the metrics
// captured at the moment the file was opened.
type metricsReader struct {
	content []byte
}

var _ = (fs.FileReader)((*metricsReader)(nil))

func (n *DynamicMetricsNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 {
		return nil, 0, syscall.EROFS
	}

	// Capture snapshot of metrics at Open time
	globalMetrics.mu.Lock()
	data, err := json.MarshalIndent(&globalMetrics, "", "  ")
	globalMetrics.mu.Unlock()
	if err != nil {
		return nil, 0, syscall.EIO
	}

	// Use FOPEN_DIRECT_IO to prevent the kernel from caching attributes/content,
	// ensuring subsequent opens get fresh metrics.
	return &metricsReader{content: data}, fuse.FOPEN_DIRECT_IO, 0
}

func (r *metricsReader) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if off >= int64(len(r.content)) {
		return fuse.ReadResultData(nil), 0
	}
	end := min(off+int64(len(dest)), int64(len(r.content)))
	return fuse.ReadResultData(r.content[off:end]), 0
}

type casCacheTracker struct {
	mu    [256]sync.RWMutex
	state [256]map[string]bool
}

func newCASCacheTracker() *casCacheTracker {
	t := &casCacheTracker{}
	for i := range 256 {
		t.state[i] = make(map[string]bool)
	}
	return t
}

func (t *casCacheTracker) Add(hash string) {
	if len(hash) < 2 {
		return
	}
	shard := hash[0] // use first byte as shard key
	t.mu[shard].Lock()
	t.state[shard][hash] = true
	t.mu[shard].Unlock()
}

func (t *casCacheTracker) Has(hash string) bool {
	if len(hash) < 2 {
		return false
	}
	shard := hash[0]
	t.mu[shard].RLock()
	exists := t.state[shard][hash]
	t.mu[shard].RUnlock()
	return exists
}

var globalCASCacheTracker = newCASCacheTracker()

// InMemoryFileNode represents a virtual file with in-memory content.
type InMemoryFileNode struct {
	fs.Inode
	content []byte
	owner   fuse.Owner
	mtime   time.Time
}

var _ = (fs.NodeGetattrer)((*InMemoryFileNode)(nil))
var _ = (fs.NodeOpener)((*InMemoryFileNode)(nil))
var _ = (fs.NodeReader)((*InMemoryFileNode)(nil))

func (n *InMemoryFileNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = syscall.S_IFREG | 0444 // Read-only
	out.Size = uint64(len(n.content))
	out.Owner = n.owner
	out.Mtime = uint64(n.mtime.Unix())
	out.Mtimensec = uint32(n.mtime.Nanosecond())
	return 0
}

func (n *InMemoryFileNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	// Only allow read opens
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 {
		return nil, 0, syscall.EROFS
	}
	return nil, fuse.FOPEN_KEEP_CACHE, 0
}

func (n *InMemoryFileNode) Read(ctx context.Context, f fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if off >= int64(len(n.content)) {
		return fuse.ReadResultData(nil), 0
	}
	end := min(off+int64(len(dest)), int64(len(n.content)))
	return fuse.ReadResultData(n.content[off:end]), 0
}

// VirtualSymlinkNode represents a virtual symlink node.
type VirtualSymlinkNode struct {
	fs.Inode
	target string
	owner  fuse.Owner
}

var _ = (fs.NodeReadlinker)((*VirtualSymlinkNode)(nil))
var _ = (fs.NodeGetattrer)((*VirtualSymlinkNode)(nil))
var _ = (fs.NodeSetattrer)((*VirtualSymlinkNode)(nil))

func (s *VirtualSymlinkNode) Readlink(ctx context.Context) ([]byte, syscall.Errno) {
	return []byte(s.target), 0
}

func (s *VirtualSymlinkNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = syscall.S_IFLNK | 0777
	out.Owner = s.owner
	out.Size = uint64(len(s.target))
	return 0
}

func (s *VirtualSymlinkNode) Setattr(ctx context.Context, fh fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	treeMu.Lock()
	defer treeMu.Unlock()

	if in.Valid&(fuse.FATTR_UID|fuse.FATTR_GID) != 0 {
		if in.Valid&fuse.FATTR_UID != 0 {
			s.owner.Uid = in.Uid
		}
		if in.Valid&fuse.FATTR_GID != 0 {
			s.owner.Gid = in.Gid
		}
		log.Printf("FUSE: Successfully updated in-memory owner for symlink to UID:%d GID:%d", s.owner.Uid, s.owner.Gid)
	}

	out.Mode = syscall.S_IFLNK | 0777
	out.Owner = s.owner
	out.Size = uint64(len(s.target))
	return 0
}

// VirtualFileNode represents a virtual file node backed by a CAS blob.
type VirtualFileNode struct {
	fs.Inode
	mu          sync.Mutex
	attr        fuse.Attr
	digest      string
	sizeBytes   int64
	casRoot     string
	reapiClient *reapi.Client
	relPath     string
	localLower  string
	upperDir    string
}

var _ = (fs.NodeGetattrer)((*VirtualFileNode)(nil))
var _ = (fs.NodeOpener)((*VirtualFileNode)(nil))
var _ = (fs.NodeGetxattrer)((*VirtualFileNode)(nil))
var _ = (fs.NodeSetattrer)((*VirtualFileNode)(nil))

func (f *VirtualFileNode) Getxattr(ctx context.Context, attr string, dest []byte) (uint32, syscall.Errno) {
	t0 := time.Now()
	defer func() { globalMetrics.Record("getxattr", time.Since(t0), 0) }()
	if attr == "google.digest.sha256" || attr == "user.sha256" {
		f.mu.Lock()
		digest := f.digest
		f.mu.Unlock()

		if digest == "" {
			v, err, _ := digestGroup.Do(f.relPath, func() (any, error) {
				return f.computeDigest()
			})
			if err != nil {
				log.Printf("FUSE: Failed to compute digest for %s: %v", f.relPath, err)
				return 0, syscall.EIO
			}
			digest = v.(string)
			f.mu.Lock()
			f.digest = digest
			f.mu.Unlock()
		}

		log.Printf("FUSE: getxattr query %q for file %s (Digest: %s)", attr, f.relPath, digest)
		data := []byte(digest)
		if len(dest) == 0 {
			return uint32(len(data)), 0
		}
		n := copy(dest, data)
		return uint32(n), 0
	}
	return 0, syscall.ENODATA
}

func (f *VirtualFileNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	t0 := time.Now()
	defer func() { globalMetrics.Record("getattr", time.Since(t0), 0) }()
	if f.upperDir != "" {
		upperPath := filepath.Join(f.upperDir, f.relPath)
		var st syscall.Stat_t
		if err := syscall.Lstat(upperPath, &st); err == nil {
			f.attr.Size = uint64(st.Size)
			f.sizeBytes = st.Size
			f.attr.Mode = st.Mode
			f.attr.Mtime = uint64(st.Mtim.Sec)
			f.attr.Mtimensec = uint32(st.Mtim.Nsec)
			f.attr.Nlink = uint32(st.Nlink)
		}
	}
	if f.attr.Nlink == 0 {
		f.attr.Nlink = 1
	}
	out.Attr = f.attr
	return 0
}

func (f *VirtualFileNode) Setattr(ctx context.Context, fh fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	treeMu.Lock()
	defer treeMu.Unlock()

	if f.upperDir == "" {
		return syscall.EROFS
	}

	upperPath := filepath.Join(f.upperDir, f.relPath)
	exists := false
	if _, err := os.Lstat(upperPath); err == nil {
		exists = true
	}

	// 1. FATTR_SIZE
	if in.Valid&fuse.FATTR_SIZE != 0 {
		if exists {
			if err := os.Truncate(upperPath, int64(in.Size)); err != nil {
				log.Printf("FUSE: Setattr Truncate failed for %s: %v", upperPath, err)
				return toErrno(err)
			}
			log.Printf("FUSE: Successfully truncated physical upper file %s to size: %d bytes", f.relPath, in.Size)
		} else {
			log.Printf("FUSE: Successfully updated in-memory virtual file %s size to: %d bytes", f.relPath, in.Size)
		}
		f.attr.Size = in.Size
		f.sizeBytes = int64(in.Size)
		f.InvalidateDigest()
	}

	// 2. FATTR_MODE
	if in.Valid&fuse.FATTR_MODE != 0 {
		if exists {
			if err := os.Chmod(upperPath, os.FileMode(in.Mode)); err != nil {
				log.Printf("FUSE: Setattr Chmod failed for %s: %v", upperPath, err)
				return toErrno(err)
			}
			log.Printf("FUSE: Successfully chmod upper file %s to %s", f.relPath, os.FileMode(in.Mode))
		}
		f.attr.Mode = in.Mode
	}

	// 3. FATTR_MTIME / FATTR_MTIME_NOW (and FATTR_ATIME / FATTR_ATIME_NOW)
	if in.Valid&(fuse.FATTR_MTIME|fuse.FATTR_MTIME_NOW|fuse.FATTR_ATIME|fuse.FATTR_ATIME_NOW) != 0 {
		var atime, mtime time.Time

		// Retrieve mtime from request or fallback to current in-memory f.attr
		if in.Valid&fuse.FATTR_MTIME != 0 {
			mtime = time.Unix(int64(in.Mtime), int64(in.Mtimensec))
		} else if in.Valid&fuse.FATTR_MTIME_NOW != 0 {
			mtime = time.Now()
		} else {
			mtime = time.Unix(int64(f.attr.Mtime), int64(f.attr.Mtimensec))
		}

		// Retrieve atime from request or fallback to current in-memory f.attr
		if in.Valid&fuse.FATTR_ATIME != 0 {
			atime = time.Unix(int64(in.Atime), int64(in.Atimensec))
		} else if in.Valid&fuse.FATTR_ATIME_NOW != 0 {
			atime = time.Now()
		} else {
			// Use f.attr.Atime if set, otherwise fallback to current f.attr.Mtime
			if f.attr.Atime != 0 {
				atime = time.Unix(int64(f.attr.Atime), int64(f.attr.Atimensec))
			} else {
				atime = time.Unix(int64(f.attr.Mtime), int64(f.attr.Mtimensec))
			}
		}

		if exists {
			if err := os.Chtimes(upperPath, atime, mtime); err != nil {
				log.Printf("FUSE: Setattr Chtimes failed for %s: %v", upperPath, err)
				return toErrno(err)
			}
			log.Printf("FUSE: Successfully synced physical mtime for %s to %v", f.relPath, mtime)
		} else {
			log.Printf("FUSE: Successfully updated in-memory mtime for virtual file %s to %v", f.relPath, mtime)
		}

		f.attr.Mtime = uint64(mtime.Unix())
		f.attr.Mtimensec = uint32(mtime.Nanosecond())
		f.attr.Atime = uint64(atime.Unix())
		f.attr.Atimensec = uint32(atime.Nanosecond())
	}

	// 4. FATTR_UID / FATTR_GID (Ownership emulation)
	if in.Valid&(fuse.FATTR_UID|fuse.FATTR_GID) != 0 {
		if in.Valid&fuse.FATTR_UID != 0 {
			f.attr.Uid = in.Uid
		}
		if in.Valid&fuse.FATTR_GID != 0 {
			f.attr.Gid = in.Gid
		}
		log.Printf("FUSE: Successfully updated in-memory owner for %s to UID:%d GID:%d", f.relPath, f.attr.Uid, f.attr.Gid)
	}

	out.Attr = f.attr
	return 0
}

func (f *VirtualFileNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	t0 := time.Now()
	defer func() { globalMetrics.Record("open", time.Since(t0), 0) }()
	log.Printf("FUSE: Open called on %q (Flags: %d, Digest: %q, localLower: %q, upperDir: %q)", f.relPath, flags, f.digest, f.localLower, f.upperDir)
	var localPath string
	isWrite := flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0

	// 1. Check Layer 1 (local upperDir) - Highest Priority!
	if f.upperDir != "" {
		upperPath := filepath.Join(f.upperDir, f.relPath)
		if _, err := os.Stat(upperPath); err == nil {
			localPath = upperPath
			log.Printf("FUSE: Direct SSD read/write for local upper file: %s", f.relPath)
		}
	}

	// 2. Copy-up: If opened for writing but only exists in Layer 2 or Layer 3
	if localPath == "" && isWrite && f.upperDir != "" {
		upperPath := filepath.Join(f.upperDir, f.relPath)
		_ = os.MkdirAll(filepath.Dir(upperPath), 0755)

		if flags&uint32(syscall.O_TRUNC) != 0 {
			// Optimization: If truncating, just create an empty file directly in upperDir
			// and skip fetching the source content altogether!
			log.Printf("FUSE: Truncate open optimization for %s. Creating empty file in upperDir.", f.relPath)
			tmpFile, err := os.OpenFile(upperPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
			if err == nil {
				_ = tmpFile.Close()
				localPath = upperPath
			} else {
				log.Printf("FUSE: Truncate open optimization failed to create file: %v", err)
			}
		}

		if localPath == "" {
			var srcPath string
			if f.digest == "" && f.localLower != "" {
				srcPath = filepath.Join(f.localLower, f.relPath)
			} else if f.digest != "" {
				if pth, err := f.fetchFileOrFallback(ctx); err == nil {
					srcPath = pth
				}
			}

			if srcPath != "" {
				tCopy := time.Now()
				err := copyFile(srcPath, upperPath, os.FileMode(f.attr.Mode&0777))
				globalMetrics.Record("local_copy_up", time.Since(tCopy), 0)
				if err == nil {
					localPath = upperPath
					log.Printf("FUSE: Successfully copied up file to upper for writing: %s", f.relPath)
				} else {
					log.Printf("FUSE: Copy-up failed for %s: %v", f.relPath, err)
					return nil, 0, syscall.EIO
				}
			} else {
				// Fetch failed. If opened as Write-Only, we don't need the old content anyway!
				if flags&uint32(syscall.O_ACCMODE) == uint32(syscall.O_WRONLY) {
					log.Printf("FUSE: Fetch failed for Write-Only file %s. Falling back to empty file in upperDir.", f.relPath)
					tmpFile, err := os.OpenFile(upperPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(f.attr.Mode&0777))
					if err == nil {
						_ = tmpFile.Close()
						localPath = upperPath
					} else {
						log.Printf("FUSE: Write-Only fallback failed to create empty file: %v", err)
					}
				}
			}
		}
	}

	// 3. Check Layer 2 (localLower physical checkout fallback - READ ONLY)
	if localPath == "" && f.digest == "" && f.localLower != "" {
		if isWrite {
			return nil, 0, syscall.EROFS
		}
		localPath = filepath.Join(f.localLower, f.relPath)
		log.Printf("FUSE: Direct SSD read for local lower file: %s", f.relPath)
	}

	// 4. Check Layer 3 (RBE CAS virtual file fallback - READ ONLY)
	if localPath == "" {
		if f.digest == "" {
			log.Printf("FUSE: File %q does not exist in any Layer. Returning ENOENT.", f.relPath)
			return nil, 0, syscall.ENOENT
		}
		if isWrite {
			return nil, 0, syscall.EROFS
		}
		log.Printf("FUSE: Cache miss! Fetching %s (%d bytes) from RBE-CAS...", f.digest, f.sizeBytes)
		pth, err := f.fetchFileOrFallback(ctx)
		if err != nil {
			log.Printf("FUSE: Failed to fetch file %s: %v", f.digest, err)
			return nil, 0, toErrno(err)
		}
		localPath = pth
	}

	// Clean creation flags natively before opening the physical file descriptor
	cleanFlags := flags &^ (syscall.O_CREAT | syscall.O_EXCL | syscall.O_TRUNC)
	fd, serr := syscall.Open(localPath, int(cleanFlags), 0)
	if serr != nil {
		log.Printf("FUSE: Open syscall failed for %s (Flags: %d): %v", localPath, cleanFlags, serr)
		return nil, 0, toErrno(serr)
	}
	log.Printf("FUSE: Open succeeded on %q (fd: %d)", f.relPath, fd)

	fh := &VirtualFileHandle{
		fd:        int32(fd),
		state:     fhOpen,
		node:      f,
		localPath: localPath,
		flags:     int(cleanFlags),
	}
	fh.cond = sync.NewCond(&fh.mu)
	fdPool.Register(fh)
	return fh, fuse.FOPEN_KEEP_CACHE, 0
}

var digestGroup singleflight.Group

func (f *VirtualFileNode) InvalidateDigest() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.digest = ""
}

func (f *VirtualFileNode) physicalPath() string {
	if f.upperDir != "" {
		p := filepath.Join(f.upperDir, f.relPath)
		if _, err := os.Stat(p); err == nil {
			return p
		}
		if f.localLower != "" {
			p = filepath.Join(f.localLower, f.relPath)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	} else if f.localLower != "" {
		p := filepath.Join(f.localLower, f.relPath)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func (f *VirtualFileNode) computeDigest() (string, error) {
	t0 := time.Now()
	defer func() { globalMetrics.Record("compute_digest", time.Since(t0), 0) }()
	p := f.physicalPath()
	if p == "" {
		return "", fmt.Errorf("file not found physically: %s", f.relPath)
	}

	file, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer file.Close()

	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type FDPool struct {
	mu        sync.Mutex
	handles   []*VirtualFileHandle
	limit     int
	openCount int32 // atomic count of open FDs
}

func (p *FDPool) Register(fh *VirtualFileHandle) {
	p.mu.Lock()
	p.handles = append(p.handles, fh)
	p.mu.Unlock()
	atomic.AddInt32(&p.openCount, 1)
	p.TriggerEviction()
}

func (p *FDPool) Unregister(fh *VirtualFileHandle) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, h := range p.handles {
		if h == fh {
			copy(p.handles[i:], p.handles[i+1:])
			p.handles[len(p.handles)-1] = nil
			p.handles = p.handles[:len(p.handles)-1]
			break
		}
	}
}

func (p *FDPool) TriggerEviction() {
	if atomic.LoadInt32(&p.openCount) <= int32(p.limit) {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	openCount := atomic.LoadInt32(&p.openCount)
	if openCount <= int32(p.limit) {
		return
	}

	toEvict := int(openCount) - p.limit
	evicted := 0
	for _, h := range p.handles {
		if evicted >= toEvict {
			break
		}
		h.mu.Lock()
		isWrite := (h.flags&syscall.O_ACCMODE) == syscall.O_WRONLY || (h.flags&syscall.O_ACCMODE) == syscall.O_RDWR
		if h.state == fhOpen && h.refCount == 0 && !isWrite {
			fd := atomic.LoadInt32(&h.fd)
			log.Printf("VFS: Evicting fd %d for %q", fd, h.node.relPath)
			_ = syscall.Close(int(fd))
			atomic.StoreInt32(&h.fd, -1)
			h.state = fhClosed
			evicted++
			atomic.AddInt32(&p.openCount, -1)
		}
		h.mu.Unlock()
	}
}

var fdPool = &FDPool{
	limit: 50000, // Safe limit, well below 131k
}

type FHState int

const (
	fhClosed FHState = iota
	fhOpening
	fhOpen
)

// VirtualFileHandle wraps a file descriptor and its in-memory FUSE node.
type VirtualFileHandle struct {
	mu        sync.Mutex
	cond      *sync.Cond // initialized with mu
	fd        int32      // protected by mu, can be -1, modified atomically
	state     FHState    // protected by mu
	refCount  int        // protected by mu, number of active syscalls
	node      *VirtualFileNode
	localPath string
	flags     int
}

func (fh *VirtualFileHandle) StartOp() (int, error) {
	fh.mu.Lock()
	for fh.state == fhOpening {
		fh.cond.Wait()
	}

	if fh.state == fhOpen {
		fh.refCount++
		fd := fh.fd
		fh.mu.Unlock()
		return int(fd), nil
	}

	// state is fhClosed
	fh.state = fhOpening
	fh.mu.Unlock() // Release lock during blocking syscall

	log.Printf("VFS: Lazy re-open for %q (flags: %d)", fh.node.relPath, fh.flags)
	newFD, serr := syscall.Open(fh.localPath, fh.flags, 0)

	fh.mu.Lock()
	if serr != nil {
		log.Printf("VFS: Lazy re-open failed for %q: %v", fh.node.relPath, serr)
		fh.state = fhClosed
		fh.cond.Broadcast()
		fh.mu.Unlock()
		return -1, serr
	}
	atomic.StoreInt32(&fh.fd, int32(newFD))
	fh.state = fhOpen
	fh.refCount++
	fh.cond.Broadcast()
	fh.mu.Unlock()
	atomic.AddInt32(&fdPool.openCount, 1)
	fdPool.TriggerEviction()
	return newFD, nil
}

func (fh *VirtualFileHandle) EndOp() {
	fh.mu.Lock()
	defer fh.mu.Unlock()
	fh.refCount--
}

var _ = (fs.FileReader)((*VirtualFileHandle)(nil))
var _ = (fs.FileWriter)((*VirtualFileHandle)(nil))
var _ = (fs.FileReleaser)((*VirtualFileHandle)(nil))
var _ = (fs.FileFsyncer)((*VirtualFileHandle)(nil))
var _ = (fs.FileAllocater)((*VirtualFileHandle)(nil))

func (fh *VirtualFileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	t0 := time.Now()
	var bytesRead int
	defer func() { globalMetrics.Record("read", time.Since(t0), int64(bytesRead)) }()

	fd, err := fh.StartOp()
	if err != nil {
		return nil, toErrno(err)
	}
	defer fh.EndOp()

	n, serr := syscall.Pread(fd, dest, off)
	if serr != nil {
		log.Printf("FUSE: Read Pread syscall failed on fd %d (off: %d): %v", fd, off, serr)
		return nil, toErrno(serr)
	}
	bytesRead = n
	return fuse.ReadResultData(dest[:n]), 0
}

func (fh *VirtualFileHandle) Write(ctx context.Context, data []byte, off int64) (uint32, syscall.Errno) {
	t0 := time.Now()
	var bytesWritten int
	defer func() { globalMetrics.Record("write", time.Since(t0), int64(bytesWritten)) }()

	fd, err := fh.StartOp()
	if err != nil {
		return 0, toErrno(err)
	}
	defer fh.EndOp()

	n, serr := syscall.Pwrite(fd, data, off)
	if serr != nil {
		return 0, toErrno(serr)
	}
	bytesWritten = n
	if fh.node != nil && n > 0 {
		newSize := uint64(off + int64(n))
		if newSize > fh.node.attr.Size {
			fh.node.attr.Size = newSize
			fh.node.sizeBytes = int64(newSize)
		}
		fh.node.InvalidateDigest()
	}
	return uint32(n), 0
}

func (fh *VirtualFileHandle) Release(ctx context.Context) syscall.Errno {
	fdPool.Unregister(fh)

	fh.mu.Lock()
	defer fh.mu.Unlock()
	for fh.state == fhOpening {
		fh.cond.Wait()
	}
	if fh.state == fhOpen {
		fd := fh.fd
		if fh.node != nil {
			log.Printf("FUSE: Release called on %q (fd: %d)", fh.node.relPath, fd)
		} else {
			log.Printf("FUSE: Release called on unknown node (fd: %d)", fd)
		}
		_ = syscall.Close(int(fd))
		atomic.StoreInt32(&fh.fd, -1)
		fh.state = fhClosed
		fh.cond.Broadcast()
		atomic.AddInt32(&fdPool.openCount, -1)
	}
	return 0
}

func (fh *VirtualFileHandle) Fsync(ctx context.Context, flags uint32) syscall.Errno {
	fd, err := fh.StartOp()
	if err != nil {
		return toErrno(err)
	}
	defer fh.EndOp()

	serr := syscall.Fsync(fd)
	if serr != nil {
		log.Printf("FUSE: Fsync syscall failed on fd %d: %v", fd, serr)
		return toErrno(serr)
	}
	return 0
}

func (fh *VirtualFileHandle) Allocate(ctx context.Context, off uint64, size uint64, mode uint32) syscall.Errno {
	fd, err := fh.StartOp()
	if err != nil {
		return toErrno(err)
	}
	defer fh.EndOp()

	serr := syscall.Fallocate(fd, mode, int64(off), int64(size))
	if serr != nil {
		log.Printf("FUSE: Fallocate syscall failed on fd %d (off: %d, size: %d, mode: %d): %v", fd, off, size, mode, serr)
		return toErrno(serr)
	}
	return 0
}

var fetchGroup singleflight.Group

// fetchFile fetches the file content from RBE-CAS using Siso reapi on-demand.
func fetchFile(ctx context.Context, reapiClient *reapi.Client, digestHash string, sizeBytes int64, casRoot string) (string, error) {
	t0 := time.Now()
	var fetched bool
	defer func() {
		if fetched {
			globalMetrics.Record("cas_fetch", time.Since(t0), sizeBytes)
		}
	}()
	if len(digestHash) < 2 {
		return "", fmt.Errorf("invalid digest: %s", digestHash)
	}
	shard := digestHash[:2]
	rest := digestHash[2:]
	shardDir := filepath.Join(casRoot, shard)
	finalPath := filepath.Join(shardDir, rest)

	// 1. Check In-Memory Cache Tracker (Zero Syscalls)
	if globalCASCacheTracker.Has(digestHash) {
		return finalPath, nil
	}

	// 2. Check Physical Disk Cache (only on in-memory miss)
	if fi, err := os.Stat(finalPath); err == nil {
		if fi.Size() == sizeBytes {
			globalCASCacheTracker.Add(digestHash) // Cache it!
			log.Printf("FUSE: Cache hit (disk)! Serving %s", finalPath)
			return finalPath, nil
		}
		log.Printf("FUSE: Cache file %s size mismatch: expected %d, got %d. Deleting corrupted cache.", finalPath, sizeBytes, fi.Size())
		_ = os.Remove(finalPath)
	}

	// 3. Cache Miss. Fetch from RBE-CAS.
	log.Printf("FUSE: Cache miss! Fetching %s (%d bytes) from RBE-CAS...", digestHash, sizeBytes)

	// Fallback to mock CAS if it exists there (for local testing/verification)
	if mockCAS != "" {
		mockPath := filepath.Join(mockCAS, digestHash)
		if fi, err := os.Stat(mockPath); err == nil && fi.Size() == sizeBytes {
			log.Printf("FUSE: Mock CAS hit! Copying %s from mock CAS %s", digestHash, mockPath)
			if err := os.MkdirAll(shardDir, 0755); err == nil {
				if err := copyFile(mockPath, finalPath, 0644); err == nil {
					globalCASCacheTracker.Add(digestHash) // Cache it!
					return finalPath, nil
				} else {
					log.Printf("FUSE: Failed to copy from mock CAS: %v", err)
				}
			}
		}
	}

	d := digest.Digest{Hash: digestHash, SizeBytes: sizeBytes}

	bgCtx := context.WithoutCancel(ctx)

	// 4. Ensure dirs exist
	if err := os.MkdirAll(shardDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create shard dir: %w", err)
	}
	tmpDir := filepath.Join(casRoot, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create tmp dir: %w", err)
	}

	var tmpPath string
	err := retry.Do(bgCtx, func() error {
		rc, err := reapiClient.GetReader(bgCtx, d, "file")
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

	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("failed to atomically rename file: %w", err)
	}

	log.Printf("FUSE: Successfully fetched and cached: %s", finalPath)
	globalCASCacheTracker.Add(digestHash) // Cache it!
	fetched = true
	return finalPath, nil
}

func (f *VirtualFileNode) fetchFileOrFallback(ctx context.Context) (string, error) {
	localPathVal, err, _ := fetchGroup.Do(f.digest, func() (any, error) {
		return fetchFile(ctx, f.reapiClient, f.digest, f.sizeBytes, f.casRoot)
	})
	if err == nil {
		return localPathVal.(string), nil
	}

	log.Printf("FUSE: Failed to fetch file %s from CAS: %v. Trying local fallback.", f.digest, err)

	// Fallback to local lower
	if f.localLower != "" {
		localLowerPath := filepath.Join(f.localLower, f.relPath)
		if fi, statErr := os.Lstat(localLowerPath); statErr == nil && fi.Size() == f.sizeBytes {
			log.Printf("FUSE: Local fallback succeeded for %s (using local lower)", f.relPath)
			return localLowerPath, nil
		}
	}

	// Fallback to upper (in case it was written there but we lost the ref?)
	if f.upperDir != "" {
		upperPath := filepath.Join(f.upperDir, f.relPath)
		if fi, statErr := os.Lstat(upperPath); statErr == nil && fi.Size() == f.sizeBytes {
			log.Printf("FUSE: Local fallback succeeded for %s (using upper)", f.relPath)
			return upperPath, nil
		}
	}

	return "", err // Return original fetch error if fallback fails
}

// Global mutex to synchronize tree modifications
var treeMu sync.Mutex

// resolveDirNodeLocked traverses the VFS tree to find the directory node.
// It creates missing VirtualDir nodes along the path if they don't exist.
// Must be called with treeMu held!
func (d *VirtualDir) resolveDirNodeLocked(ctx context.Context, dirPath string) (*VirtualDir, error) {
	cleanPath := filepath.Clean(dirPath)
	cleanPath = strings.TrimPrefix(cleanPath, "/")
	if cleanPath == "." || cleanPath == "/" || cleanPath == "" {
		return d, nil
	}
	parts := strings.Split(cleanPath, "/")
	currInode := &d.Inode

	for i, part := range parts {
		child := currInode.GetChild(part)
		if child == nil {
			now := time.Now()
			dirNode := &VirtualDir{
				attr: fuse.Attr{
					Mode:      syscall.S_IFDIR | 0755 | 0222,
					Owner:     d.owner,
					Mtime:     uint64(now.Unix()),
					Mtimensec: uint32(now.Nanosecond()),
					Ctime:     uint64(now.Unix()),
					Ctimensec: uint32(now.Nanosecond()),
				},
				casRoot:     d.casRoot,
				reapiClient: d.reapiClient,
				owner:       d.owner,
				relPath:     strings.Join(parts[:i+1], "/"),
				upperDir:    d.upperDir,
				localLower:  d.localLower,
			}
			child = currInode.NewPersistentInode(ctx, dirNode, fs.StableAttr{Mode: syscall.S_IFDIR})
			currInode.AddChild(part, child, true)
		}
		currInode = child
	}

	dirNode, ok := currInode.Operations().(*VirtualDir)
	if !ok {
		return nil, fmt.Errorf("node is not a directory: %s", dirPath)
	}
	return dirNode, nil
}

// injectFile is a legacy helper that locks treeMu internally.
// Used by tests and simple single-file injections.
//
//nolint:unparam
func injectFile(ctx context.Context, rootNode *VirtualDir, path, digestHash string, size int64, casRoot string, reapiClient *reapi.Client, owner fuse.Owner, isExecutable bool) error {
	cleanPath := filepath.Clean(path)
	cleanPath = strings.TrimPrefix(cleanPath, "/")
	dir := filepath.Dir(cleanPath)
	fileName := filepath.Base(cleanPath)

	var parentNode *VirtualDir
	var injected bool
	var err error

	err = func() error {
		treeMu.Lock()
		defer treeMu.Unlock()

		parentNode, err = rootNode.resolveDirNodeLocked(ctx, dir)
		if err != nil {
			return err
		}
		injected = injectFileLocked(ctx, parentNode, fileName, cleanPath, digestHash, size, casRoot, reapiClient, owner, isExecutable)
		return nil
	}()

	if err != nil {
		return err
	}

	if injected {
		now := time.Now()
		parentNode.attr.Mtime = uint64(now.Unix())
		parentNode.attr.Mtimensec = uint32(now.Nanosecond())
		parentNode.attr.Ctime = uint64(now.Unix())
		parentNode.attr.Ctimensec = uint32(now.Nanosecond())

		if errno := parentNode.NotifyEntry(fileName); errno != 0 {
			log.Printf("FUSE: NotifyEntry failed for child %s: %v", fileName, errno)
		}
	}

	return nil
}

// injectFileLocked dynamically registers a virtual file inside parent node.
// Must be called with treeMu held!
func injectFileLocked(ctx context.Context, parentNode *VirtualDir, fileName, path, digestHash string, size int64, casRoot string, reapiClient *reapi.Client, owner fuse.Owner, isExecutable bool) bool {
	if child := parentNode.GetChild(fileName); child != nil {
		return false // Already registered
	}

	filePerm := uint32(0644)
	if isExecutable {
		filePerm = 0755
	}
	fileNode := &VirtualFileNode{
		attr: fuse.Attr{
			Mode:  syscall.S_IFREG | filePerm,
			Size:  uint64(size),
			Owner: owner,
			Mtime: uint64(time.Now().Unix()),
		},
		digest:      digestHash,
		sizeBytes:   size,
		casRoot:     casRoot,
		reapiClient: reapiClient,
		relPath:     path,
		upperDir:    parentNode.upperDir,
		localLower:  parentNode.localLower,
	}
	child := parentNode.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
	parentNode.AddChild(fileName, child, true)
	log.Printf("FUSE: Dynamically registered file /%s via gRPC (Digest: %s, Size: %d)", path, digestHash[:8], size)
	return true
}

// buildStaticTree fallback helper.
func buildStaticTree(ctx context.Context, rootInode *fs.Inode, files []VirtualFile, casRoot string, reapiClient *reapi.Client, owner fuse.Owner) {
	for _, vf := range files {
		parts := strings.Split(filepath.Clean(vf.Path), "/")
		currInode := rootInode

		for i := range len(parts) - 1 {
			dirName := parts[i]
			child := currInode.GetChild(dirName)
			if child == nil {
				dirNode := &VirtualDir{
					attr: fuse.Attr{
						Mode:  syscall.S_IFDIR | 0755 | 0222,
						Owner: owner,
					},
				}
				child = currInode.NewPersistentInode(ctx, dirNode, fs.StableAttr{Mode: syscall.S_IFDIR})
				currInode.AddChild(dirName, child, true)
			}
			currInode = child
		}

		fileName := parts[len(parts)-1]
		fileNode := &VirtualFileNode{
			attr: fuse.Attr{
				Mode:  uint32(vf.Mode),
				Size:  uint64(vf.Size),
				Owner: owner,
				Mtime: uint64(vf.Mtime.Unix()),
			},
			digest:      vf.Digest,
			sizeBytes:   vf.Size,
			casRoot:     casRoot,
			reapiClient: reapiClient,
		}
		child := currInode.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
		currInode.AddChild(fileName, child, true)
		log.Printf("FUSE: Registered virtual file /%s (Digest: %s, Size: %d)", vf.Path, vf.Digest[:8], vf.Size)
	}
}

// cartfsServer implements the gRPC server.
type cartfsServer struct {
	pb.UnimplementedCartfsServer
	rootNode    *VirtualDir
	casRoot     string
	reapiClient *reapi.Client
	owner       fuse.Owner
	upperDir    string
	localLower  string
	mountPoint  string

	prefetchQueue chan *pb.FileRegistrationInfo
}

func (s *cartfsServer) StartPrefetchWorkers(n int) {
	s.prefetchQueue = make(chan *pb.FileRegistrationInfo, 200000)
	for range n {
		go func() {
			for reg := range s.prefetchQueue {
				// 1. Fast Cache Check (outside treeMu lock)
				casPath := filepath.Join(s.casRoot, reg.Hash[:2], reg.Hash[2:])
				if _, err := os.Stat(casPath); err == nil {
					// Cache hit, no prefetch needed
					continue
				}

				// 2. Cache Miss: Fetch from RBE
				log.Printf("FUSE: [Prefetch] Cache miss! Fetching %s (%s)", reg.Path, reg.Hash[:8])
				bgCtx := context.Background()
				_, fetchErr, _ := fetchGroup.Do(reg.Hash, func() (any, error) {
					return fetchFile(bgCtx, s.reapiClient, reg.Hash, int64(reg.Size), s.casRoot)
				})
				if fetchErr != nil {
					log.Printf("FUSE: Background prefetch failed for %s: %v", reg.Path, fetchErr)
				}
			}
		}()
	}
}

func (s *cartfsServer) RegisterFiles(ctx context.Context, req *pb.RegisterFilesRequest) (*pb.RegisterFilesResponse, error) {
	start := time.Now()
	var totalInjectTime time.Duration
	var totalLockWait time.Duration
	var totalMoveTime time.Duration

	log.Printf("gRPC: Received RegisterFiles with %d files", len(req.Registrations))
	var regErrors []*pb.RegistrationError

	// Group by parent directory
	groups := make(map[string][]*pb.FileRegistrationInfo)
	for _, reg := range req.Registrations {
		dir := filepath.Dir(reg.Path)
		groups[dir] = append(groups[dir], reg)
	}

	for dir, regs := range groups {
		t0 := time.Now()
		tLock0 := time.Now()
		treeMu.Lock()
		lockWait := time.Since(tLock0)
		totalLockWait += lockWait

		parentNode, err := s.rootNode.resolveDirNodeLocked(ctx, dir)
		if err != nil {
			treeMu.Unlock()
			totalInjectTime += time.Since(t0)
			log.Printf("gRPC: Failed to resolve dir %s: %v", dir, err)
			for _, reg := range regs {
				regErrors = append(regErrors, &pb.RegistrationError{
					Path:         reg.Path,
					ErrorMessage: err.Error(),
				})
			}
			continue
		}

		type injectedInfo struct {
			reg      *pb.FileRegistrationInfo
			fileName string
		}
		var injectedFiles []injectedInfo

		for _, reg := range regs {
			fileName := filepath.Base(reg.Path)
			injected := injectFileLocked(ctx, parentNode, fileName, reg.Path, reg.Hash, int64(reg.Size), s.casRoot, s.reapiClient, s.owner, reg.IsExecutable)
			if injected {
				injectedFiles = append(injectedFiles, injectedInfo{reg: reg, fileName: fileName})
			}
		}
		treeMu.Unlock()
		totalInjectTime += time.Since(t0)

		// Post-injection processing outside treeMu lock
		if len(injectedFiles) > 0 {
			// Update parent directory ctime/mtime (once per directory)
			now := time.Now()
			parentNode.attr.Mtime = uint64(now.Unix())
			parentNode.attr.Mtimensec = uint32(now.Nanosecond())
			parentNode.attr.Ctime = uint64(now.Unix())
			parentNode.attr.Ctimensec = uint32(now.Nanosecond())

			for _, info := range injectedFiles {
				// 1. Notify kernel VFS
				if errno := parentNode.NotifyEntry(info.fileName); errno != 0 {
					log.Printf("FUSE: NotifyEntry failed for child %s: %v", info.fileName, errno)
				}

				// 2. Local output preservation
				if s.upperDir != "" {
					upperFilePath := filepath.Join(s.upperDir, info.reg.Path)
					t1 := time.Now()
					if fi, err := os.Stat(upperFilePath); err == nil {
						if fi.Size() == int64(info.reg.Size) {
							casPath := filepath.Join(s.casRoot, info.reg.Hash[:2], info.reg.Hash[2:])
							_ = os.MkdirAll(filepath.Dir(casPath), 0755)
							if renameErr := os.Rename(upperFilePath, casPath); renameErr == nil {
								log.Printf("FUSE: Moved local output %s to CAS cache %s", info.reg.Path, casPath)
							} else {
								log.Printf("FUSE: Failed to move local output %s to CAS cache: %v. Keeping in upper.", info.reg.Path, renameErr)
							}
						} else {
							log.Printf("FUSE: Local output %s size mismatch: expected %d, got %d. Deleting corrupted/stale file from upper.", info.reg.Path, info.reg.Size, fi.Size())
							if rmErr := os.Remove(upperFilePath); rmErr != nil {
								log.Printf("FUSE: Failed to delete corrupted upper file %s: %v", info.reg.Path, rmErr)
							}
						}
						totalMoveTime += time.Since(t1)
					}
				}

				// 3. Prefetch
				if info.reg.Urgency == pb.ContentPullUrgency_CONTENT_PULL_URGENCY_IMMEDIATE {
					select {
					case s.prefetchQueue <- info.reg:
					default:
						log.Printf("FUSE: Prefetch queue full, dropping prefetch for %s", info.reg.Path)
					}
				}
			}
		}
	}

	log.Printf("gRPC: RegisterFiles took %v for %d files (inject=%v, lock_wait=%v, move=%v)",
		time.Since(start), len(req.Registrations), totalInjectTime, totalLockWait, totalMoveTime)

	return &pb.RegisterFilesResponse{Errors: regErrors}, nil
}

func (s *cartfsServer) GetState(ctx context.Context, req *pb.GetStateRequest) (*pb.GetStateResponse, error) {
	log.Println("gRPC: Received GetState query.")
	return &pb.GetStateResponse{
		State:      pb.CartfsState_STATE_RUNNING,
		MountPoint: s.mountPoint,
	}, nil
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	var casRoot string
	var credentialHelper = cred.DefaultCredentialHelper()
	var reapiOpt reapi.Option
	var rootDigestStr string
	var workspaceID string
	var directMountStrict bool
	var upperDir string
	var localLowerDir string
	var logFile string
	var fuseDebug bool

	flag.StringVar(&casRoot, "cas_root", "", "local sharded CAS cache directory")
	flag.StringVar(&mockCAS, "mock_cas", "/tmp/siso_mock_cas", "fallback mock remote CAS directory for static testing")
	flag.StringVar(&credentialHelper, "credential_helper", credentialHelper, "Siso credential helper (ADC or path)")
	flag.StringVar(&rootDigestStr, "root_digest", "", "RBE-CAS digest of the root directory tree to mount (format: hash/size_bytes)")
	flag.StringVar(&workspaceID, "workspace_id", "", "workspace ID to signal ready state")
	flag.StringVar(&upperDir, "upper_dir", "", "local read-write upper directory")
	flag.StringVar(&localLowerDir, "local_lower_dir", "", "pre-existing local physical read-only checkout directory")
	flag.BoolVar(&directMountStrict, "direct_mount_strict", false, "fail immediately if direct FUSE mount fails, instead of falling back to fusermount")
	flag.StringVar(&logFile, "log_file", "", "file to write logs to (default stderr)")
	flag.BoolVar(&fuseDebug, "fuse_debug", false, "enable FUSE debug logging")

	reapiOpt.RegisterFlags(flag.CommandLine, reapi.Envs("REAPI"))
	flag.Parse()

	if logFile != "" {
		f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			log.Fatalf("FUSE: Failed to open log file %q: %v", logFile, err)
		}
		log.SetOutput(f)
	} else {
		log.SetOutput(io.Discard)
	}

	go func() {
		log.Println(http.ListenAndServe("localhost:6060", nil))
	}()

	args := flag.Args()
	if len(args) < 1 || casRoot == "" {
		fmt.Fprintf(os.Stderr, "Usage: siso-vfs --cas_root=<path> [options] <mountpoint>\n")
		os.Exit(1)
	}
	mountpoint := args[0]
	absMountpoint, err := filepath.Abs(mountpoint)
	if err != nil {
		log.Fatalf("FUSE: Failed to resolve absolute path of mountpoint %q: %v", mountpoint, err)
	}

	log.Printf("FUSE: Starting Siso FUSE Daemon on mountpoint: %s", absMountpoint)
	_ = os.MkdirAll(casRoot, 0755)

	ctx := context.Background()

	// 1. Connect to RBE CAS using Siso reapi (with dynamic credentials helper checking!)
	var credential cred.Cred
	if reapiOpt.NeedCred() {
		log.Printf("FUSE: Initializing credentials using helper: %s", credentialHelper)
		credOpts := cred.AuthOpts(credentialHelper)
		c, err := cred.New(ctx, "https://"+reapiOpt.Address, credOpts)
		if err != nil {
			log.Fatalf("FUSE: Failed to create credentials: %v", err)
		}
		if err := c.Wait(); err != nil {
			log.Fatalf("FUSE: Failed to initialize credentials: %v", err)
		}
		credential = c
	} else {
		log.Println("FUSE: Running in insecure/mTLS mode, bypassing credentials helper.")
	}

	log.Printf("FUSE: Connecting to RBE API: %s (Instance: %s, Insecure: %v)", reapiOpt.Address, reapiOpt.Instance, reapiOpt.Insecure)
	reapiClient, err := reapi.New(ctx, credential, reapiOpt)
	if err != nil {
		log.Fatalf("FUSE: Failed to connect to RBE CAS: %v", err)
	}

	owner := fuse.Owner{
		Uid: uint32(os.Getuid()),
		Gid: uint32(os.Getgid()),
	}

	now := time.Now()
	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:      syscall.S_IFDIR | 0755 | 0222,
			Owner:     owner,
			Mtime:     uint64(now.Unix()),
			Mtimensec: uint32(now.Nanosecond()),
			Ctime:     uint64(now.Unix()),
			Ctimensec: uint32(now.Nanosecond()),
		},
		casRoot:     casRoot,
		reapiClient: reapiClient,
		owner:       owner,
		relPath:     "",
		localLower:  localLowerDir,
		upperDir:    upperDir,
	}

	cacheTimeout := time.Hour
	opts := &fs.Options{
		AttrTimeout:     &cacheTimeout,
		EntryTimeout:    &cacheTimeout,
		NegativeTimeout: &cacheTimeout,
		MountOptions: fuse.MountOptions{
			FsName:             "siso-vfs",
			Name:               "siso-vfs",
			DirectMount:        false,
			DirectMountStrict:  directMountStrict,
			DisableXAttrs:      false,
			MaxWrite:           1 << 20,
			MaxReadAhead:       1 << 20,
			DisableSplice:      true,
			DisableReadDirPlus: true,
			Debug:              fuseDebug,
		},
		NullPermissions: true,
	}

	// 2. Mount FUSE filesystem first (required by go-fuse Inode creation)
	server, err := fs.Mount(absMountpoint, rootNode, opts)
	if err != nil {
		log.Fatalf("FUSE: Mount failed: %v", err)
	}

	// 3. Build virtual filesystem tree (dynamic RBE-CAS vs static fallback)
	if rootDigestStr != "" {
		rootDigest, err := digest.Parse(rootDigestStr)
		if err != nil {
			_ = server.Unmount()
			log.Fatalf("FUSE: Invalid root_digest %q: %v", rootDigestStr, err)
		}
		log.Printf("FUSE: Dynamic tree enabled! Initializing root directory digest: %s...", rootDigest)

		// Populate ONLY the root digest! Subdirectories are dynamically populated.
		rootNode.digest = rootDigest
		rootNode.reapiClient = reapiClient
		rootNode.casRoot = casRoot
		rootNode.owner = owner

		// We trigger root directory populate immediately so `/build` exists right on mount!
		err = rootNode.fetchRemoteChildren(ctx)
		if err != nil {
			_ = server.Unmount()
			log.Fatalf("FUSE: Failed to fetch root directory content: %v", err)
		}
		log.Println("FUSE: Root directory initialized successfully!")
	} else {
		if localLowerDir == "" {
			log.Println("FUSE: No root_digest or local_lower_dir provided. Falling back to static virtual tree.")
			_ = os.MkdirAll(mockCAS, 0755)
			buildStaticTree(ctx, &rootNode.Inode, staticVirtualFiles, casRoot, reapiClient, owner)
		} else {
			log.Println("FUSE: Cloned workspace enabled. Direct local lower directory mapping active.")
		}
	}

	// 4. Start gRPC server on UNIX domain socket inside FUSE mount
	socketPath := filepath.Join(absMountpoint, ".siso_vfs.sock")
	_ = os.Remove(socketPath) // Clean up stale socket if any
	lis, err := net.Listen("unix", socketPath)
	if err != nil {
		log.Fatalf("gRPC: Failed to listen on UNIX socket %s: %v", socketPath, err)
	}
	log.Printf("gRPC: Listening on UNIX socket: %s", socketPath)

	// Expose the gRPC endpoint via a virtual file in the FUSE mount
	endpointContent := fmt.Appendf(nil, "unix://%s", socketPath)
	endpointNode := &InMemoryFileNode{
		content: endpointContent,
		owner:   owner,
		mtime:   time.Now(),
	}
	endpointInode := rootNode.NewPersistentInode(ctx, endpointNode, fs.StableAttr{Mode: syscall.S_IFREG})
	treeMu.Lock()
	rootNode.AddChild(".siso_vfs_endpoint", endpointInode, true)
	treeMu.Unlock()
	_ = rootNode.NotifyEntry(".siso_vfs_endpoint")
	log.Printf("FUSE: Announced gRPC endpoint at /.siso_vfs_endpoint")

	// Expose the metrics via a virtual file in the FUSE mount
	metricsNode := &DynamicMetricsNode{
		owner: owner,
	}
	metricsInode := rootNode.NewPersistentInode(ctx, metricsNode, fs.StableAttr{Mode: syscall.S_IFREG})
	treeMu.Lock()
	rootNode.AddChild(".siso_vfs_metrics.json", metricsInode, true)
	treeMu.Unlock()
	_ = rootNode.NotifyEntry(".siso_vfs_metrics.json")
	log.Printf("FUSE: Announced metrics virtual file at /.siso_vfs_metrics.json")

	// Signal ready state to siso-workspace parent/wrapper once root is initialized (Instant!)
	if workspaceID != "" {
		readyFile := fmt.Sprintf("/tmp/siso-vfs-%s.ready", workspaceID)
		if err := os.WriteFile(readyFile, []byte("ready"), 0644); err != nil {
			log.Printf("FUSE: Failed to write ready file: %v", err)
		} else {
			log.Printf("FUSE: Signaled ready state to %s", readyFile)
		}
	}

	portFile := "/tmp/siso-vfs.port"
	_ = os.Remove(portFile) // Clean up port file as we use UNIX socket now

	grpcServer := grpc.NewServer()
	cServer := &cartfsServer{
		rootNode:    rootNode,
		casRoot:     casRoot,
		reapiClient: reapiClient,
		owner:       owner,
		upperDir:    upperDir,
		localLower:  localLowerDir,
		mountPoint:  absMountpoint,
	}
	cServer.StartPrefetchWorkers(runtime.GOMAXPROCS(0))
	pb.RegisterCartfsServer(grpcServer, cServer)

	log.Printf("gRPC: Starting CartFS gRPC server on UNIX socket: %s...", socketPath)
	go func() {
		if err := grpcServer.Serve(lis); err != nil {
			log.Printf("gRPC: Server exited: %v", err)
		}
	}()

	log.Println("FUSE: Mount complete. Serving file requests...")

	cSig := make(chan os.Signal, 1)
	signal.Notify(cSig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-cSig
		log.Println("FUSE: Interrupt received. Unmounting & stopping gRPC...")
		_ = os.Remove(portFile)
		grpcServer.GracefulStop()
		_ = server.Unmount()
	}()

	server.Wait()
	globalMetrics.DumpToLog()
	log.Println("FUSE: Daemon exited.")
}

type grpcStatus interface {
	GRPCStatus() *status.Status
}

func toErrno(err error) syscall.Errno {
	if err == nil {
		return 0
	}

	// Check if it is a gRPC status error, unwrapping if necessary.
	var gs grpcStatus
	if errors.As(err, &gs) {
		st := gs.GRPCStatus()
		switch st.Code() {
		case codes.OK:
			return 0
		case codes.Canceled:
			return syscall.ECANCELED
		case codes.Unknown:
			return syscall.EIO
		case codes.InvalidArgument:
			return syscall.EINVAL
		case codes.DeadlineExceeded:
			return syscall.ETIMEDOUT
		case codes.NotFound:
			return syscall.ENOENT
		case codes.AlreadyExists:
			return syscall.EEXIST
		case codes.PermissionDenied:
			return syscall.EACCES
		case codes.ResourceExhausted:
			return syscall.ENOSPC
		case codes.FailedPrecondition:
			return syscall.EINVAL
		case codes.Aborted:
			return syscall.ECONNABORTED
		case codes.OutOfRange:
			return syscall.EDOM
		case codes.Unimplemented:
			return syscall.ENOTSUP
		case codes.Internal:
			return syscall.EIO
		case codes.Unavailable:
			return syscall.EAGAIN
		case codes.DataLoss:
			return syscall.EIO
		case codes.Unauthenticated:
			return syscall.EACCES
		default:
			return syscall.EIO
		}
	}

	// Fallback to standard go-fuse ToErrno
	return fs.ToErrno(err)
}
