// Package main implements a minimal read-only FUSE daemon with gRPC CartFS server.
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
	"google.golang.org/grpc"

	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"
)

// VirtualFile represents a virtual file metadata served by the FUSE layer.
type VirtualFile struct {
	Path   string
	Size   int64
	Digest string
	Mode   os.FileMode
	Mtime  time.Time
}

// Hardcoded list of virtual files for Phase 2.1
var virtualFiles = []VirtualFile{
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

// VirtualDir represents a virtual directory node.
type VirtualDir struct {
	fs.Inode
	attr fuse.Attr
}

var _ = (fs.NodeGetattrer)((*VirtualDir)(nil))

func (d *VirtualDir) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr = d.attr
	return 0
}

// VirtualFileNode represents a virtual file node backed by a CAS blob.
type VirtualFileNode struct {
	fs.Inode
	attr    fuse.Attr
	digest  string
	casRoot string
	mockCAS string
}

var _ = (fs.NodeGetattrer)((*VirtualFileNode)(nil))
var _ = (fs.NodeOpener)((*VirtualFileNode)(nil))

func (f *VirtualFileNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Attr = f.attr
	return 0
}

func (f *VirtualFileNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	localPath, err := fetchFile(f.digest, f.casRoot, f.mockCAS)
	if err != nil {
		log.Printf("FUSE: Failed to fetch file %s: %v", f.digest, err)
		return nil, 0, fs.ToErrno(err)
	}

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

// fetchFile handles sharding and atomic writes for FUSE on-demand fetching.
func fetchFile(digest, casRoot, mockCAS string) (string, error) {
	if len(digest) < 2 {
		return "", fmt.Errorf("invalid digest: %s", digest)
	}
	shard := digest[:2]
	rest := digest[2:]
	shardDir := filepath.Join(casRoot, shard)
	finalPath := filepath.Join(shardDir, rest)

	if _, err := os.Stat(finalPath); err == nil {
		log.Printf("FUSE: Cache hit! Serving %s", finalPath)
		return finalPath, nil
	}

	mockPath := filepath.Join(mockCAS, digest)
	if _, err := os.Stat(mockPath); err != nil {
		return "", fmt.Errorf("file %s not found in mock CAS (%s)", digest, mockPath)
	}

	if err := os.MkdirAll(shardDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create shard dir: %w", err)
	}

	tmpDir := filepath.Join(casRoot, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create tmp dir: %w", err)
	}

	tmpFile, err := os.CreateTemp(tmpDir, "temp_fetch_")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	mockFile, err := os.Open(mockPath)
	if err != nil {
		return "", fmt.Errorf("failed to open mock file: %w", err)
	}
	defer mockFile.Close()

	if _, err := io.Copy(tmpFile, mockFile); err != nil {
		return "", fmt.Errorf("failed to copy file content: %w", err)
	}
	_ = tmpFile.Close()

	log.Printf("FUSE: Cache miss! Copying %s -> %s", mockPath, finalPath)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", fmt.Errorf("failed to atomically rename file: %w", err)
	}

	return finalPath, nil
}

// Global mutex to synchronize dynamic tree modifications from gRPC RegisterFiles
var treeMu sync.Mutex

// injectFile dynamically registers a virtual file in FUSE tree.
func injectFile(ctx context.Context, rootNode *VirtualDir, path, digest string, size int64, casRoot, mockCAS string, owner fuse.Owner) error {
	treeMu.Lock()
	defer treeMu.Unlock()

	parts := strings.Split(filepath.Clean(path), "/")
	currInode := &rootNode.Inode

	// Create nested parent directories.
	for i := 0; i < len(parts)-1; i++ {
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

	// Create file Inode.
	fileName := parts[len(parts)-1]
	fileNode := &VirtualFileNode{
		attr: fuse.Attr{
			Mode:  syscall.S_IFREG | 0644,
			Size:  uint64(size),
			Owner: owner,
			Mtime: uint64(time.Now().Unix()),
		},
		digest:  digest,
		casRoot: casRoot,
		mockCAS: mockCAS,
	}
	child := currInode.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
	currInode.AddChild(fileName, child, true)
	log.Printf("FUSE: Dynamically registered file /%s via gRPC (Digest: %s, Size: %d)", path, digest[:8], size)
	return nil
}

// buildTree constructs the initial virtual tree.
func buildTree(ctx context.Context, rootInode *fs.Inode, files []VirtualFile, casRoot, mockCAS string, owner fuse.Owner) {
	for _, vf := range files {
		parts := strings.Split(filepath.Clean(vf.Path), "/")
		currInode := rootInode

		for i := 0; i < len(parts)-1; i++ {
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
				Mode:  syscall.S_IFREG | uint32(vf.Mode),
				Size:  uint64(vf.Size),
				Owner: owner,
				Mtime: uint64(vf.Mtime.Unix()),
			},
			digest:  vf.Digest,
			casRoot: casRoot,
			mockCAS: mockCAS,
		}
		child := currInode.NewPersistentInode(ctx, fileNode, fs.StableAttr{Mode: syscall.S_IFREG})
		currInode.AddChild(fileName, child, true)
		log.Printf("FUSE: Registered virtual file /%s (Digest: %s, Size: %d)", vf.Path, vf.Digest[:8], vf.Size)
	}
}

// cartfsServer implements the gRPC server.
type cartfsServer struct {
	pb.UnimplementedCartfsServer
	rootNode *VirtualDir
	casRoot  string
	mockCAS  string
	owner    fuse.Owner
}

func (s *cartfsServer) RegisterFiles(ctx context.Context, req *pb.RegisterFilesRequest) (*pb.RegisterFilesResponse, error) {
	log.Printf("gRPC: Received RegisterFiles with %d files", len(req.Registrations))
	var regErrors []*pb.RegistrationError

	for _, reg := range req.Registrations {
		err := injectFile(ctx, s.rootNode, reg.Path, reg.Hash, int64(reg.Size), s.casRoot, s.mockCAS, s.owner)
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

func main() {
	var casRoot string
	var mockCAS string
	flag.StringVar(&casRoot, "cas_root", "", "local sharded CAS cache directory")
	flag.StringVar(&mockCAS, "mock_cas", "", "mock remote CAS source directory")
	flag.Parse()

	args := flag.Args()
	if len(args) < 1 || casRoot == "" || mockCAS == "" {
		fmt.Fprintf(os.Stderr, "Usage: siso-fs --cas_root=<path> --mock_cas=<path> <mountpoint>\n")
		os.Exit(1)
	}
	mountpoint := args[0]

	log.Printf("FUSE: Starting Siso FUSE Daemon on mountpoint: %s", mountpoint)

	_ = os.MkdirAll(casRoot, 0755)
	_ = os.MkdirAll(mockCAS, 0755)

	owner := fuse.Owner{
		Uid: uint32(os.Getuid()),
		Gid: uint32(os.Getgid()),
	}

	rootNode := &VirtualDir{
		attr: fuse.Attr{
			Mode:  syscall.S_IFDIR | 0755 | 0222,
			Owner: owner,
		},
	}

	cacheTimeout := time.Hour
	opts := &fs.Options{
		AttrTimeout:  &cacheTimeout,
		EntryTimeout: &cacheTimeout,
		MountOptions: fuse.MountOptions{
			FsName:        "siso-fs",
			Name:          "siso-fs",
			DirectMount:   true,
			DisableXAttrs: true,
			MaxWrite:      1 << 20,
			MaxReadAhead:  1 << 20,
		},
		NullPermissions: true,
	}

	server, err := fs.Mount(mountpoint, rootNode, opts)
	if err != nil {
		log.Fatalf("FUSE: Mount failed: %v", err)
	}

	ctx := context.Background()
	buildTree(ctx, &rootNode.Inode, virtualFiles, casRoot, mockCAS, owner)

	// Start gRPC server on a dynamic port to avoid address already in use conflicts.
	lis, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		log.Fatalf("gRPC: Failed to listen: %v", err)
	}
	port := lis.Addr().(*net.TCPAddr).Port
	log.Printf("gRPC: Allocated dynamic port: %d", port)

	// Write port to a temporary file so the client can read it.
	portFile := "/tmp/siso-fs.port"
	if err := os.WriteFile(portFile, []byte(fmt.Sprintf("%d", port)), 0644); err != nil {
		log.Printf("gRPC: Failed to write port file: %v", err)
	}

	grpcServer := grpc.NewServer()
	pb.RegisterCartfsServer(grpcServer, &cartfsServer{
		rootNode: rootNode,
		casRoot:  casRoot,
		mockCAS:  mockCAS,
		owner:    owner,
	})

	log.Printf("gRPC: Starting CartFS gRPC server on localhost:%d...", port)
	go func() {
		if err := grpcServer.Serve(lis); err != nil {
			log.Printf("gRPC: Server exited: %v", err)
		}
	}()

	log.Println("FUSE: Mount complete. Serving file requests...")

	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-c
		log.Println("FUSE: Interrupt received. Unmounting & stopping gRPC...")
		_ = os.Remove(portFile)
		grpcServer.GracefulStop()
		_ = server.Unmount()
	}()

	server.Wait()
	log.Println("FUSE: Daemon exited.")
}
