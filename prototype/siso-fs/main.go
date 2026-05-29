// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package main implements a read-only FUSE daemon integrated with Siso's reapi package supporting Lazy Directory Fetching.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"
)

// VirtualFile represents static virtual file metadata.
type VirtualFile struct {
	Path   string
	Size   int64
	Digest string
	Mode   os.FileMode
	Mtime  time.Time
}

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
		Size:   23,
		Digest: "4b512511aa704117d51faa815231f958fc96b7c0d891d48b92f524a4cc48ef00", // `{"build": "successful"}\n`
		Mode:   0644,
		Mtime:  time.Unix(1716800000, 0),
	},
}

// VirtualDir represents a virtual directory node with RBE CAS support.
type VirtualDir struct {
	fs.Inode
	attr        fuse.Attr
	digest      digest.Digest
	reapiClient *reapi.Client
	casRoot     string
	owner       fuse.Owner
	once        sync.Once
}

var _ = (fs.NodeGetattrer)((*VirtualDir)(nil))
var _ = (fs.NodeLookuper)((*VirtualDir)(nil))
var _ = (fs.NodeOpendirer)((*VirtualDir)(nil))

func (d *VirtualDir) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr = d.attr
	return 0
}

// fetchAndBuildChildren fetches the directory proto from CAS and registers immediate children.
func (d *VirtualDir) fetchAndBuildChildren(ctx context.Context) error {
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

	// 1. Register Files
	for _, f := range dir.Files {
		fd := digest.FromProto(f.Digest)
		fileNode := &VirtualFileNode{
			attr: fuse.Attr{
				Mode:  syscall.S_IFREG | 0644,
				Size:  uint64(fd.SizeBytes),
				Owner: d.owner,
				Mtime: uint64(time.Now().Unix()),
			},
			digest:      fd.Hash,
			sizeBytes:   fd.SizeBytes,
			casRoot:     d.casRoot,
			reapiClient: d.reapiClient,
		}
		if f.IsExecutable {
			fileNode.attr.Mode |= 0111
		}
		child := d.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
		d.AddChild(f.Name, child, true)
		log.Printf("FUSE: [Lazy] Registered virtual file /%s/%s (Digest: %s, Size: %d)", d.digest.Hash[:8], f.Name, fd.Hash[:8], fd.SizeBytes)
	}

	// 2. Register Symlinks
	for _, sl := range dir.Symlinks {
		slNode := &VirtualSymlinkNode{
			target: sl.Target,
			owner:  d.owner,
		}
		child := d.NewPersistentInode(ctx, slNode, fs.StableAttr{Mode: syscall.S_IFLNK})
		d.AddChild(sl.Name, child, true)
		log.Printf("FUSE: [Lazy] Registered virtual symlink /%s/%s -> %s", d.digest.Hash[:8], sl.Name, sl.Target)
	}

	// 3. Register child Directories (Lazy: just allocate VirtualDir with digest!)
	for _, childDir := range dir.Directories {
		childDigest := digest.FromProto(childDir.Digest)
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
			digest:      childDigest, // Pass digest for on-demand descent
			reapiClient: d.reapiClient,
			casRoot:     d.casRoot,
			owner:       d.owner,
		}
		childInode := d.NewPersistentInode(ctx, dirNode, fs.StableAttr{Mode: syscall.S_IFDIR})
		d.AddChild(childDir.Name, childInode, true)
		log.Printf("FUSE: [Lazy] Registered virtual directory /%s/%s (Digest: %s)", d.digest.Hash[:8], childDir.Name, childDigest.Hash[:8])
	}

	// Update parent directory mtime and ctime to force caching invalidation
	now := time.Now()
	d.attr.Mtime = uint64(now.Unix())
	d.attr.Mtimensec = uint32(now.Nanosecond())
	d.attr.Ctime = uint64(now.Unix())
	d.attr.Ctimensec = uint32(now.Nanosecond())

	log.Printf("FUSE: [Lazy] Populated directory %s, updated mtime to: %d.%d", d.digest.Hash[:8], d.attr.Mtime, d.attr.Mtimensec)
	return nil
}

func (d *VirtualDir) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	var fetchErr error
	d.once.Do(func() {
		if d.digest.IsZero() {
			return
		}
		fetchErr = d.fetchAndBuildChildren(ctx)
	})
	if fetchErr != nil {
		log.Printf("FUSE: Lookup failed for lazily fetched dir %s: %v", d.digest, fetchErr)
		return nil, syscall.EIO
	}

	childInode := d.GetChild(name)
	if childInode == nil {
		return nil, syscall.ENOENT
	}

	if embed, ok := childInode.Operations().(fs.NodeGetattrer); ok {
		var attrOut fuse.AttrOut
		_ = embed.Getattr(ctx, nil, &attrOut)
		out.Attr = attrOut.Attr
	}
	return childInode, 0
}

func (d *VirtualDir) Opendir(ctx context.Context) syscall.Errno {
	var fetchErr error
	d.once.Do(func() {
		if d.digest.IsZero() {
			return
		}
		fetchErr = d.fetchAndBuildChildren(ctx)
	})
	if fetchErr != nil {
		log.Printf("FUSE: Opendir failed for lazily fetched dir %s: %v", d.digest, fetchErr)
		return syscall.EIO
	}
	return 0
}

// VirtualSymlinkNode represents a virtual symlink node.
type VirtualSymlinkNode struct {
	fs.Inode
	target string
	owner  fuse.Owner
}

var _ = (fs.NodeReadlinker)((*VirtualSymlinkNode)(nil))
var _ = (fs.NodeGetattrer)((*VirtualSymlinkNode)(nil))

func (s *VirtualSymlinkNode) Readlink(ctx context.Context) ([]byte, syscall.Errno) {
	return []byte(s.target), 0
}

func (s *VirtualSymlinkNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = syscall.S_IFLNK | 0777
	out.Owner = s.owner
	return 0
}

// VirtualFileNode represents a virtual file node backed by a CAS blob.
type VirtualFileNode struct {
	fs.Inode
	attr        fuse.Attr
	digest      string
	sizeBytes   int64
	casRoot     string
	reapiClient *reapi.Client
}

var _ = (fs.NodeGetattrer)((*VirtualFileNode)(nil))
var _ = (fs.NodeOpener)((*VirtualFileNode)(nil))
var _ = (fs.NodeGetxattrer)((*VirtualFileNode)(nil))

func (f *VirtualFileNode) Getxattr(ctx context.Context, attr string, dest []byte) (uint32, syscall.Errno) {
	if attr == "google.digest.sha256" || attr == "user.sha256" {
		log.Printf("FUSE: getxattr query %q for file (Digest: %s)", attr, f.digest)
		data := []byte(f.digest)
		if len(dest) == 0 {
			return uint32(len(data)), 0
		}
		n := copy(dest, data)
		return uint32(n), 0
	}
	return 0, syscall.ENODATA
}

func (f *VirtualFileNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr = f.attr
	return 0
}

func (f *VirtualFileNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	localPathVal, err, _ := fetchGroup.Do(f.digest, func() (any, error) {
		return fetchFile(ctx, f.reapiClient, f.digest, f.sizeBytes, f.casRoot)
	})
	if err != nil {
		log.Printf("FUSE: Failed to fetch file %s: %v", f.digest, err)
		return nil, 0, fs.ToErrno(err)
	}
	localPath := localPathVal.(string)

	fd, serr := syscall.Open(localPath, syscall.O_RDONLY, 0)
	if serr != nil {
		return nil, 0, fs.ToErrno(serr)
	}

	return &VirtualFileHandle{fd: fd}, fuse.FOPEN_KEEP_CACHE, 0
}

// VirtualFileHandle wraps a file descriptor.
type VirtualFileHandle struct {
	fd int
}

var _ = (fs.FileReader)((*VirtualFileHandle)(nil))
var _ = (fs.FileReleaser)((*VirtualFileHandle)(nil))

func (fh *VirtualFileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	return fuse.ReadResultFd(uintptr(fh.fd), off, len(dest)), 0
}

func (fh *VirtualFileHandle) Release(ctx context.Context) syscall.Errno {
	_ = syscall.Close(fh.fd)
	return 0
}

var fetchGroup singleflight.Group

// fetchFile fetches the file content from RBE-CAS using Siso reapi on-demand.
func fetchFile(ctx context.Context, reapiClient *reapi.Client, digestHash string, sizeBytes int64, casRoot string) (string, error) {
	if len(digestHash) < 2 {
		return "", fmt.Errorf("invalid digest: %s", digestHash)
	}
	shard := digestHash[:2]
	rest := digestHash[2:]
	shardDir := filepath.Join(casRoot, shard)
	finalPath := filepath.Join(shardDir, rest)

	// 1. Check Cache Hit
	if _, err := os.Stat(finalPath); err == nil {
		log.Printf("FUSE: Cache hit! Serving %s", finalPath)
		return finalPath, nil
	}

	// 2. Cache Miss. Fetch from RBE-CAS.
	log.Printf("FUSE: Cache miss! Fetching %s (%d bytes) from RBE-CAS...", digestHash, sizeBytes)
	d := digest.Digest{Hash: digestHash, SizeBytes: sizeBytes}

	// Fetch using Siso reapi client GetReader
	bgCtx := context.WithoutCancel(ctx)
	rc, err := reapiClient.GetReader(bgCtx, d, "file")
	if err != nil {
		return "", fmt.Errorf("failed to fetch blob from RBE-CAS: %w", err)
	}
	defer rc.Close()

	// 3. Ensure dirs exist
	if err := os.MkdirAll(shardDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create shard dir: %w", err)
	}
	tmpDir := filepath.Join(casRoot, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create tmp dir: %w", err)
	}

	// Atomic Write
	tmpFile, err := os.CreateTemp(tmpDir, "temp_fetch_")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	if _, err := io.Copy(tmpFile, rc); err != nil {
		return "", fmt.Errorf("failed to copy content from RBE-CAS: %w", err)
	}
	_ = tmpFile.Close()

	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", fmt.Errorf("failed to atomically rename file: %w", err)
	}

	log.Printf("FUSE: Successfully fetched and cached: %s", finalPath)
	return finalPath, nil
}

// Global mutex to synchronize tree modifications
var treeMu sync.Mutex

// injectFile dynamically registers a virtual file inside FUSE tree.
func injectFile(ctx context.Context, rootNode *VirtualDir, path, digestHash string, size int64, casRoot string, reapiClient *reapi.Client, owner fuse.Owner) error {
	treeMu.Lock()
	defer treeMu.Unlock()

	parts := strings.Split(filepath.Clean(path), "/")
	currInode := &rootNode.Inode

	for i := range len(parts) - 1 {
		dirName := parts[i]
		child := currInode.GetChild(dirName)
		if child == nil {
			now := time.Now()
			dirNode := &VirtualDir{
				attr: fuse.Attr{
					Mode:      syscall.S_IFDIR | 0755 | 0222,
					Owner:     owner,
					Mtime:     uint64(now.Unix()),
					Mtimensec: uint32(now.Nanosecond()),
					Ctime:     uint64(now.Unix()),
					Ctimensec: uint32(now.Nanosecond()),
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
			Mode:  syscall.S_IFREG | 0644,
			Size:  uint64(size),
			Owner: owner,
			Mtime: uint64(time.Now().Unix()),
		},
		digest:      digestHash,
		sizeBytes:   size,
		casRoot:     casRoot,
		reapiClient: reapiClient,
	}
	child := currInode.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
	currInode.AddChild(fileName, child, true)

	// Send FUSE protocol notification to invalidate the kernel VFS dentry cache
	_ = currInode.NotifyEntry(fileName)

	// Update parent directory ctime/mtime to force kernel VFS invalidation
	if dirNode, ok := currInode.Operations().(*VirtualDir); ok {
		now := time.Now()
		dirNode.attr.Mtime = uint64(now.Unix())
		dirNode.attr.Mtimensec = uint32(now.Nanosecond())
		dirNode.attr.Ctime = uint64(now.Unix())
		dirNode.attr.Ctimensec = uint32(now.Nanosecond())
	}

	log.Printf("FUSE: Dynamically registered file /%s via gRPC (Digest: %s, Size: %d)", path, digestHash[:8], size)
	return nil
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
}

func (s *cartfsServer) RegisterFiles(ctx context.Context, req *pb.RegisterFilesRequest) (*pb.RegisterFilesResponse, error) {
	log.Printf("gRPC: Received RegisterFiles with %d files", len(req.Registrations))
	var regErrors []*pb.RegistrationError

	for _, reg := range req.Registrations {
		err := injectFile(ctx, s.rootNode, reg.Path, reg.Hash, int64(reg.Size), s.casRoot, s.reapiClient, s.owner)
		if err == nil && s.upperDir != "" {
			// Force kernel OverlayFS merged directory cache invalidation
			// by physically touching the corresponding directory in the upper ext4 local disk layer.
			upperDirPath := filepath.Join(s.upperDir, filepath.Dir(reg.Path))
			_ = os.MkdirAll(upperDirPath, 0755)
			now := time.Now()
			_ = os.Chtimes(upperDirPath, now, now)
		}
		if err != nil {
			log.Printf("gRPC: Failed to register %s: %v", reg.Path, err)
			regErrors = append(regErrors, &pb.RegistrationError{
				Path:         reg.Path,
				ErrorMessage: err.Error(),
			})
		}
	}

	return &pb.RegisterFilesResponse{Errors: regErrors}, nil
}

func (s *cartfsServer) GetState(ctx context.Context, req *pb.GetStateRequest) (*pb.GetStateResponse, error) {
	log.Println("gRPC: Received GetState query.")
	return &pb.GetStateResponse{
		State:      pb.CartfsState_STATE_RUNNING,
		MountPoint: "/siso/workspace",
	}, nil
}

func main() {
	var casRoot string
	var mockCAS string
	var credentialHelper = cred.DefaultCredentialHelper()
	var reapiOpt reapi.Option
	var rootDigestStr string
	var workspaceID string
	var directMountStrict bool
	var upperDir string

	flag.StringVar(&casRoot, "cas_root", "", "local sharded CAS cache directory")
	flag.StringVar(&mockCAS, "mock_cas", "/tmp/siso_mock_cas", "fallback mock remote CAS directory for static testing")
	flag.StringVar(&credentialHelper, "credential_helper", credentialHelper, "Siso credential helper (ADC or path)")
	flag.StringVar(&rootDigestStr, "root_digest", "", "RBE-CAS digest of the root directory tree to mount (format: hash/size_bytes)")
	flag.StringVar(&workspaceID, "workspace_id", "", "workspace ID to signal ready state")
	flag.StringVar(&upperDir, "upper_dir", "", "OverlayFS upper directory to mirror registered files into")
	flag.BoolVar(&directMountStrict, "direct_mount_strict", false, "fail immediately if direct FUSE mount fails, instead of falling back to fusermount")

	reapiOpt.RegisterFlags(flag.CommandLine, reapi.Envs("REAPI"))
	flag.Parse()

	args := flag.Args()
	if len(args) < 1 || casRoot == "" {
		fmt.Fprintf(os.Stderr, "Usage: siso-fs --cas_root=<path> [options] <mountpoint>\n")
		os.Exit(1)
	}
	mountpoint := args[0]

	log.Printf("FUSE: Starting Siso FUSE Daemon on mountpoint: %s", mountpoint)
	_ = os.MkdirAll(casRoot, 0755)

	ctx := context.Background()

	// 1. Connect to RBE CAS using Siso reapi (with dynamic credentials helper checking!)
	var credential cred.Cred
	var err error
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
	}

	cacheTimeout := time.Hour
	opts := &fs.Options{
		AttrTimeout:  &cacheTimeout,
		EntryTimeout: &cacheTimeout,
		MountOptions: fuse.MountOptions{
			FsName:            "siso-fs",
			Name:              "siso-fs",
			DirectMount:       true,
			DirectMountStrict: directMountStrict,
			DisableXAttrs:     false,
			MaxWrite:          1 << 20,
			MaxReadAhead:      1 << 20,
		},
		NullPermissions: true,
	}

	// 2. Mount FUSE filesystem first (required by go-fuse Inode creation)
	server, err := fs.Mount(mountpoint, rootNode, opts)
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
		err = rootNode.fetchAndBuildChildren(ctx)
		if err != nil {
			_ = server.Unmount()
			log.Fatalf("FUSE: Failed to fetch root directory content: %v", err)
		}
		log.Println("FUSE: Root directory initialized successfully!")
	} else {
		log.Println("FUSE: No root_digest provided. Falling back to static virtual tree.")
		_ = os.MkdirAll(mockCAS, 0755)
		buildStaticTree(ctx, &rootNode.Inode, staticVirtualFiles, casRoot, reapiClient, owner)
	}

	// Signal ready state to siso-workspace parent/wrapper once root is initialized (Instant!)
	if workspaceID != "" {
		readyFile := fmt.Sprintf("/tmp/siso-fs-%s.ready", workspaceID)
		if err := os.WriteFile(readyFile, []byte("ready"), 0644); err != nil {
			log.Printf("FUSE: Failed to write ready file: %v", err)
		} else {
			log.Printf("FUSE: Signaled ready state to %s", readyFile)
		}
	}

	// 4. Start gRPC server on dynamic port
	lis, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		log.Fatalf("gRPC: Failed to listen: %v", err)
	}
	port := lis.Addr().(*net.TCPAddr).Port
	log.Printf("gRPC: Allocated dynamic port: %d", port)

	portFile := "/tmp/siso-fs.port"
	if err := os.WriteFile(portFile, fmt.Appendf(nil, "%d", port), 0644); err != nil {
		log.Printf("gRPC: Failed to write port file: %v", err)
	}

	grpcServer := grpc.NewServer()
	pb.RegisterCartfsServer(grpcServer, &cartfsServer{
		rootNode:    rootNode,
		casRoot:     casRoot,
		reapiClient: reapiClient,
		owner:       owner,
		upperDir:    upperDir,
	})

	log.Printf("gRPC: Starting CartFS gRPC server on localhost:%d...", port)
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
	log.Println("FUSE: Daemon exited.")
}
