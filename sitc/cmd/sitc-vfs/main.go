// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Binary sitc-vfs mounts the FUSE filesystem and serves the Cartfs gRPC
// API on a UNIX socket inside the mount.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/hashigo/digest"
	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/reapi"
	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"

	"go.chromium.org/build/sitc/cas"
	"go.chromium.org/build/sitc/internal/fusemount"
	"go.chromium.org/build/sitc/internal/logf"
	"go.chromium.org/build/sitc/metrics"
	"go.chromium.org/build/sitc/server"
	"go.chromium.org/build/sitc/vfs"

	_ "net/http/pprof"
)

// reapiFlagSet reports whether any reapi_* flag was given explicitly on
// the command line (as opposed to the registered defaults).
func reapiFlagSet() bool {
	set := false
	flag.Visit(func(f *flag.Flag) {
		if strings.HasPrefix(f.Name, "reapi_") {
			set = true
		}
	})
	return set
}

// checkDigestFunction rejects digest functions the local store cannot serve.
// Empty means the reapi default, SHA-256.
func checkDigestFunction(name string) error {
	if name != "" && name != "sha256" {
		return fmt.Errorf("unsupported --reapi_digest_function %q: sitc-vfs only supports sha256", name)
	}
	return nil
}

func waitStartupGate(fd int) error {
	if fd < 0 {
		return nil
	}
	f := os.NewFile(uintptr(fd), "sitc-startup-gate")
	if f == nil {
		return fmt.Errorf("invalid startup gate fd %d", fd)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("read startup gate: %w", err)
	}
	if len(data) != 1 || data[0] != 1 {
		return fmt.Errorf("invalid startup gate data %v", data)
	}
	return nil
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	var casRoot string
	var mockCAS string
	var credentialHelper = cred.DefaultCredentialHelper()
	var reapiOpt reapi.Option
	var rootDigestStr string
	var directMountStrict bool
	var upperDir string
	var localLowerDir string
	var logFile string
	var logLevel string
	var fuseDebug bool
	var mountTag string
	var startupGateFD int

	flag.StringVar(&casRoot, "cas_root", "", "local sharded CAS cache directory")
	flag.StringVar(&mountTag, "mount_tag", "", "FUSE mount source tag used to identify this mount in /proc/self/mountinfo (default sitc-vfs-<pid>)")
	flag.StringVar(&mockCAS, "mock_cas", "", "local directory used as a fallback CAS for testing (blobs stored as plain files named by hash)")
	flag.StringVar(&credentialHelper, "credential_helper", credentialHelper, "Siso credential helper (ADC or path)")
	flag.StringVar(&rootDigestStr, "root_digest", "", "RBE-CAS digest of the root directory tree to mount (format: hash/size_bytes)")
	flag.StringVar(&upperDir, "upper_dir", "", "local read-write upper directory")
	flag.StringVar(&localLowerDir, "local_lower_dir", "", "pre-existing local physical read-only checkout directory")
	flag.BoolVar(&directMountStrict, "direct_mount_strict", false, "fail immediately if direct FUSE mount fails, instead of falling back to fusermount")
	flag.StringVar(&logFile, "log_file", "", "file to write logs to (logging is disabled without it)")
	flag.StringVar(&logLevel, "log_level", "info", "log level: debug, info, warn or error. debug logs every FUSE operation")
	flag.BoolVar(&fuseDebug, "fuse_debug", false, "enable FUSE debug logging")
	flag.IntVar(&startupGateFD, "startup_gate_fd", -1, "inherited startup gate fd (internal)")
	prefetchTree := flag.Bool("prefetch_tree", true, "warm the shared blob cache by walking the remote tree in the background (the cache has no GC, so it grows toward the full checkout size)")
	prefetchMaxFileSize := flag.Int64("prefetch_max_file_size", 0, "skip prefetching blobs larger than this many bytes; they are fetched on demand instead (0 = no limit)")
	casMaxBytes := flag.Int64("cas_max_bytes", 0, "shrink the local blob cache below this size at startup, deleting least recently used blobs first; blobs used within the last hour are kept (0 = no GC)")
	pprofAddr := flag.String("pprof_addr", "", "serve pprof on this address (e.g. localhost:6060); disabled when empty")

	reapiOpt.RegisterFlags(flag.CommandLine, reapi.Envs("REAPI"))
	flag.Parse()
	if err := waitStartupGate(startupGateFD); err != nil {
		log.Fatalf("FUSE: Startup gate: %v", err)
	}

	// The local store hashes SHA-256 and derives 64-hex sharded paths, so it
	// can only serve a SHA-256 backend. Plumbing a digest.Function through the
	// store and namespace is future work; until then reject anything else at
	// startup instead of computing wrong hashes. Empty means the reapi default,
	// SHA-256.
	if err := checkDigestFunction(reapiOpt.DigestFunction); err != nil {
		log.Fatalf("FUSE: %v", err)
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(logLevel)); err != nil {
		log.Fatalf("FUSE: Invalid -log_level %q: %v", logLevel, err)
	}
	if logFile != "" {
		f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			log.Fatalf("FUSE: Failed to open log file %q: %v", logFile, err)
		}
		// Startup errors still go through the stdlib logger.
		log.SetOutput(f)
		slog.SetDefault(slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: level})))
	} else {
		log.SetOutput(io.Discard)
		slog.SetDefault(slog.New(slog.DiscardHandler))
	}

	if *pprofAddr != "" {
		go func() {
			logf.Infof("pprof server exited: %v", http.ListenAndServe(*pprofAddr, nil))
		}()
	}

	args := flag.Args()
	if len(args) < 1 || casRoot == "" {
		fmt.Fprintf(os.Stderr, "Usage: sitc-vfs --cas_root=<path> [options] <mountpoint>\n")
		os.Exit(1)
	}
	mountpoint := args[0]
	absMountpoint, err := filepath.Abs(mountpoint)
	if err != nil {
		log.Fatalf("FUSE: Failed to resolve absolute path of mountpoint %q: %v", mountpoint, err)
	}

	var rootDigest digest.Digest
	if rootDigestStr != "" {
		rootDigest, err = digest.Parse(rootDigestStr)
		if err != nil {
			log.Fatalf("FUSE: Invalid root_digest %q: %v", rootDigestStr, err)
		}
	}

	logf.Infof("FUSE: Starting Siso FUSE Daemon on mountpoint: %s", absMountpoint)
	if err := os.MkdirAll(casRoot, 0755); err != nil {
		log.Fatalf("FUSE: Failed to create CAS root %q: %v", casRoot, err)
	}

	ctx := context.Background()
	// walkCtx stops the background tree prefetch on shutdown.
	walkCtx, walkCancel := context.WithCancel(ctx)

	// 1. Connect to RBE CAS using Siso reapi (with dynamic credentials helper checking!)
	// With --mock_cas and no explicit reapi flags every blob is local, so
	// no credentials and no remote client are needed. That is how the tests
	// run on hermetic hosts without ADC or LUCI credentials.
	var reapiClient *reapi.Client
	if mockOnly := mockCAS != "" && !reapiFlagSet(); mockOnly {
		logf.Infof("FUSE: Mock CAS only (%s); skipping credentials and remote client.", mockCAS)
	} else {
		var credential cred.Cred
		if reapiOpt.NeedCred() {
			logf.Infof("FUSE: Initializing credentials using helper: %s", credentialHelper)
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
			logf.Infof("FUSE: Running in insecure/mTLS mode, bypassing credentials helper.")
		}

		logf.Infof("FUSE: Connecting to RBE API: %s (Instance: %s, Insecure: %v)", reapiOpt.Address, reapiOpt.Instance, reapiOpt.Insecure)
		reapiClient, err = reapi.New(ctx, credential, reapiOpt)
		if err != nil {
			log.Fatalf("FUSE: Failed to connect to RBE CAS: %v", err)
		}
	}

	m := metrics.New()
	casStore := cas.NewStore(casRoot, mockCAS, reapiClient, m)
	casStore.SetPrefetchMaxFileSize(*prefetchMaxFileSize)
	if *casMaxBytes > 0 {
		// Before the mount serves anything: a GC pass racing live fetches
		// or lazily reopened blob descriptors could tear reads.
		if _, err := casStore.GC(*casMaxBytes, time.Hour); err != nil {
			logf.Warnf("FUSE: CAS GC failed: %v", err)
		}
	}
	v := vfs.New(vfs.Config{
		UpperDir:   upperDir,
		LocalLower: localLowerDir,
		RootDigest: rootDigest,
		CAS:        casStore,
		Owner: fuse.Owner{
			Uid: uint32(os.Getuid()),
			Gid: uint32(os.Getgid()),
		},
		Metrics: m,
	})

	// The mount source tag lets sitc prove a mount is its own (read back from
	// /proc/self/mountinfo) before unmounting. sitc clone passes a random
	// exact tag; a hand-started daemon defaults to sitc-vfs-<pid>.
	if mountTag == "" {
		mountTag = fmt.Sprintf("sitc-vfs-%d", os.Getpid())
	}
	opts := v.FSOptions(fuse.MountOptions{
		FsName:            mountTag,
		Name:              "sitc-vfs",
		DirectMount:       false,
		DirectMountStrict: directMountStrict,
		DisableXAttrs:     false,
		MaxWrite:          1 << 20,
		MaxReadAhead:      1 << 20,
		// The kernel default of 12 background requests throttles
		// parallel builds badly.
		MaxBackground:        512,
		EnableSymlinkCaching: true,
		DisableSplice:        true,
		DisableReadDirPlus:   true,
		Debug:                fuseDebug,
	})

	// 2. Mount FUSE filesystem first (required by go-fuse Inode creation).
	// A crashed daemon leaves a wedged mount behind that makes this fail;
	// recover it first.
	fusemount.RecoverStale(absMountpoint)
	fuseServer, err := fs.Mount(absMountpoint, v.Root(), opts)
	if err != nil {
		log.Fatalf("FUSE: Mount failed: %v", err)
	}

	// 3. Build virtual filesystem tree (remote RBE-CAS tree, local checkout or empty)
	if !rootDigest.IsZero() {
		logf.Infof("FUSE: Dynamic tree enabled! Initializing root directory digest: %s...", rootDigest)
		// Fetch the root directory immediately so the tree is usable right
		// after mounting. Subdirectories are populated lazily.
		if err := v.FetchRootDirectory(ctx); err != nil {
			_ = fuseServer.Unmount()
			log.Fatalf("FUSE: Failed to fetch root directory content: %v", err)
		}
		logf.Infof("FUSE: Root directory initialized successfully!")
		if *prefetchTree {
			// The walk races the build on purpose: readiness is not gated
			// on it, it just warms the shared blob cache in full batches.
			go func() {
				t0 := time.Now()
				stats, err := casStore.PrefetchTree(walkCtx, rootDigest)
				if err != nil {
					logf.Infof("FUSE: Tree prefetch canceled after %v: dirs=%d files=%d bytes=%d errors=%d: %v",
						time.Since(t0), stats.Dirs, stats.Files, stats.Bytes, stats.Errors, err)
					return
				}
				m.Record("tree_prefetch", time.Since(t0), stats.Bytes)
				logf.Infof("FUSE: Tree prefetch done in %v: dirs=%d files=%d bytes=%d errors=%d",
					time.Since(t0), stats.Dirs, stats.Files, stats.Bytes, stats.Errors)
			}()
		}
	} else if localLowerDir != "" {
		logf.Infof("FUSE: Cloned workspace enabled. Direct local lower directory mapping active.")
	} else {
		logf.Infof("FUSE: No root_digest or local_lower_dir provided. Serving an empty tree.")
	}

	// 4. Start gRPC server on UNIX domain socket inside FUSE mount
	socketPath := filepath.Join(absMountpoint, vfs.SocketName)
	// best-effort: a stale socket only matters if the listen below fails.
	_ = os.Remove(socketPath)
	lis, err := net.Listen("unix", socketPath)
	if err != nil {
		_ = fuseServer.Unmount()
		log.Fatalf("gRPC: Failed to listen on UNIX socket %s: %v", socketPath, err)
	}
	logf.Infof("gRPC: Listening on UNIX socket: %s", socketPath)

	// Expose the gRPC endpoint and the metrics via virtual files in the mount.
	// The endpoint file also serves as the readiness signal: sitc
	// clone polls for it inside the mount.
	v.AddVirtualFile(ctx, vfs.EndpointFileName, fmt.Appendf(nil, "unix://%s", socketPath))
	logf.Infof("FUSE: Announced gRPC endpoint at /%s", vfs.EndpointFileName)
	v.AddMetricsFile(ctx, vfs.MetricsFileName)
	logf.Infof("FUSE: Announced metrics virtual file at /%s", vfs.MetricsFileName)

	grpcServer := server.NewGRPCServer()
	cServer := server.New(v, casStore, absMountpoint)
	// Prefetch workers only generate demand; the CAS store batches their
	// fetches into few RPCs. The pool must be able to fill the batch
	// conveyor, or a high-latency backend leaves most batch slots empty.
	cServer.StartPrefetchWorkers(cas.PrefetchPoolSize)
	pb.RegisterCartfsServer(grpcServer, cServer)

	logf.Infof("gRPC: Starting Cartfs gRPC server on UNIX socket: %s...", socketPath)
	go func() {
		if err := grpcServer.Serve(lis); err != nil {
			logf.Infof("gRPC: Server exited: %v", err)
		}
	}()

	logf.Infof("FUSE: Mount complete. Serving file requests...")

	cSig := make(chan os.Signal, 1)
	signal.Notify(cSig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-cSig
		logf.Infof("FUSE: Interrupt received. Unmounting & stopping gRPC...")
		walkCancel()
		grpcServer.GracefulStop()
		if err := fuseServer.Unmount(); err != nil {
			logf.Warnf("FUSE: Clean unmount failed (%v); forcing", err)
			fusemount.ForceUnmount(absMountpoint)
		}
	}()

	fuseServer.Wait()
	m.DumpToLog()
	logf.Infof("FUSE: Daemon exited.")
}
