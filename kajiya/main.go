// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Kajiya is an RBE-compatible REAPI backend implementation used as a testing
// server during development of Chromium's new build tooling. It is not meant
// for production use, but can be very useful for local testing of any remote
// execution related code.
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/reflection"

	"go.chromium.org/build/kajiya/actioncache"
	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/capabilities"
	"go.chromium.org/build/kajiya/execution"
	"go.chromium.org/build/kajiya/execution/localexec"

	_ "net/http/pprof" // import to let pprof register its HTTP handlers
)

var (
	dataDir         = flag.String("dir", getDefaultDataDir(), "the directory to store our data in")
	listen          = flag.String("listen", "localhost:50051", "the address to listen on (e.g. localhost:50051 or unix:///tmp/kajiya.sock)")
	enableCache     = flag.Bool("cache", true, "whether to enable the action cache service")
	enableExecution = flag.Bool("execution", true, "whether to enable the execution service")
	pprofAddr       = flag.String("pprof_addr", "", `listen address for "go tool pprof". e.g. "localhost:6060"`)
	cpuprofile      = flag.String("cpuprofile", "", "write cpu profile to file")
	tlsCertFile     = flag.String("tls_cert_file", "", "TLS certificate file")
	tlsKeyFile      = flag.String("tls_key_file", "", "TLS key file")
	sandboxStrategy = flag.String("sandbox", "overlayfs", "sandbox strategy to use (one of: files, overlayfs, nested-overlayfs)")
	discardUploads  = flag.Bool("discard_uploads", false, "if true, discard all uploaded CAS data (useful for testing)")
	quiet           = flag.Bool("quiet", false, "if true, suppress non-error log output")
)

func getDefaultDataDir() string {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(cacheDir, "kajiya")
}

func main() {
	flag.Parse()

	// Enable the internal randomness pool for UUID generation, which can improve
	// performance when generating many UUIDs.
	uuid.EnableRandPool()

	// Reset the umask to a known value, so we know which permissions newly
	// created files and directories will have.
	blobstore.ResetUmask()

	// Enable CPU profiling if requested.
	if *cpuprofile != "" {
		if !*quiet {
			log.Printf("📈 CPU profiling enabled, writing to %v", *cpuprofile)
		}
		f, err := os.Create(*cpuprofile)
		if err != nil {
			log.Fatalf("failed to create file for CPU profile: %v", err)
		}
		err = pprof.StartCPUProfile(f)
		if err != nil {
			log.Fatalf("failed to start CPU profiler: %v", err)
		}
		defer pprof.StopCPUProfile()
	}

	// Start an HTTP server that can be used to profile Kajiya during runtime if requested.
	if *pprofAddr != "" {
		// https://pkg.go.dev/net/http/pprof
		if !*quiet {
			log.Printf("⏱️ pprof is enabled, listening at http://%s/debug/pprof/\n", *pprofAddr)
		}
		go func() {
			if err := http.ListenAndServe(*pprofAddr, nil); err != http.ErrServerClosed {
				log.Fatalf("pprof http listener: %v", err)
			}
		}()
		defer func() {
			log.Printf("pprof is still listening at http://%s/debug/pprof/\n", *pprofAddr)
			log.Printf("Press Ctrl-C to terminate the process")
			sigch := make(chan os.Signal, 1)
			signal.Notify(sigch, os.Interrupt, syscall.SIGTERM)
			<-sigch
		}()
	}

	// Ensure our data directory exists.
	if *dataDir == "" {
		log.Fatalf("no data directory specified")
	}
	if !*quiet {
		log.Printf("💾 using data directory: %v", *dataDir)
	}
	if err := os.MkdirAll(*dataDir, 0755); err != nil {
		log.Fatalf("failed to create data directory: %v", err)
	}

	// Listen on the specified address.
	network, addr := parseAddress(*listen)
	listener, err := net.Listen(network, addr)
	if err != nil {
		log.Fatalf("failed to listen: %v", err)
	}
	if !*quiet {
		log.Printf("🛜 listening on %v", listener.Addr())
	}

	// Create the gRPC server and register the services.
	grpcServer, err := createServer(*dataDir)
	if err != nil {
		log.Fatalf("failed to create server: %v", err)
	}

	// Handle interrupts gracefully.
	HandleInterrupt(func() {
		grpcServer.GracefulStop()
	})

	// Start serving.
	if err := grpcServer.Serve(listener); err != nil {
		log.Fatalf("failed to serve: %v", err)
	}
}

// parseAddress parses the listen address from the command line flag.
// The address can be a TCP address (e.g. localhost:50051) or a Unix domain socket (e.g. unix:///tmp/kajiya.sock).
func parseAddress(addr string) (string, string) {
	network := "tcp"
	if strings.HasPrefix(addr, "unix://") {
		network = "unix"
		addr = addr[len("unix://"):]
	}
	return network, addr
}

// createServer creates a new gRPC server and registers the services.
func createServer(dataDir string) (*grpc.Server, error) {
	// If either the cert or key file is specified, both must be.
	if (*tlsCertFile == "") != (*tlsKeyFile == "") {
		log.Fatalf("both --tls_cert_file and --tls_key_file must be specified")
	}

	// Create tls based credential.
	var opts []grpc.ServerOption
	if *tlsCertFile != "" {
		if !*quiet {
			log.Printf("🔒 using TLS certificate %v and key %v", filepath.Base(*tlsCertFile), filepath.Base(*tlsKeyFile))
		}
		creds, err := credentials.NewServerTLSFromFile(*tlsCertFile, *tlsKeyFile)
		if err != nil {
			log.Fatalf("failed to load TLS certificate and key: %v", err)
		}
		opts = append(opts, grpc.Creds(creds))
	}

	s := grpc.NewServer(opts...)

	// REAPI Capabilities service
	capabilities.Register(s)
	if !*quiet {
		log.Printf("✅ capabilities service")
	}

	// REAPI ContentAddressableStorage and ByteStream services
	casDir := filepath.Join(dataDir, "cas")
	cas, err := blobstore.New(casDir)
	if err != nil {
		return nil, err
	}
	uploadDir := filepath.Join(casDir, "tmp")
	blobstoreOpts := []blobstore.Option{
		blobstore.WithLocalStorage(cas),
		blobstore.WithUploadDir(uploadDir),
		blobstore.DiscardUploadedBlobs(*discardUploads),
		blobstore.Quiet(*quiet),
	}
	if err := blobstore.Register(s, blobstoreOpts...); err != nil {
		return nil, err
	}
	if !*quiet {
		log.Printf("✅ content-addressable storage service")
	}

	// REAPI ActionCache service
	var ac *actioncache.ActionCache
	if *enableCache {
		acDir := filepath.Join(dataDir, "ac")
		actioncacheOpts := []actioncache.Option{
			actioncache.WithLocalCache(acDir),
			actioncache.WithCAS(cas),
			actioncache.Quiet(*quiet),
		}
		if err := actioncache.Register(s, actioncacheOpts...); err != nil {
			return nil, err
		}
		if !*quiet {
			log.Printf("✅ action cache service")
		}
	} else {
		log.Printf("⚠️ action cache service disabled")
	}

	// REAPI Execution service
	if *enableExecution {
		execDir := filepath.Join(dataDir, "exec")
		localExecOpts := []localexec.Option{
			localexec.WithBaseDir(execDir),
			localexec.WithCAS(cas),
			localexec.WithSandboxStrategy(*sandboxStrategy),
			localexec.Quiet(*quiet),
		}
		executor, err := localexec.New(localExecOpts...)
		if err != nil {
			return nil, err
		}

		executionOpts := []execution.Option{
			execution.WithActionCache(ac),
			execution.WithCAS(cas),
			execution.WithExecutor(executor),
			execution.Quiet(*quiet),
		}
		if err := execution.Register(s, executionOpts...); err != nil {
			return nil, err
		}
		if !*quiet {
			log.Printf("✅ execution service")
		}
	} else {
		log.Printf("⚠️ execution service disabled")
	}

	// gRPC Reflection service
	reflection.Register(s)
	if !*quiet {
		log.Printf("✅ gRPC reflection service")
	}

	return s, nil
}

// HandleInterrupt calls 'fn' in a separate goroutine on SIGTERM or Ctrl+C.
//
// When SIGTERM or Ctrl+C comes for a second time, logs to stderr and kills
// the process immediately via os.Exit(1).
//
// Returns a callback that can be used to remove the installed signal handlers.
func HandleInterrupt(fn func()) (stopper func()) {
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		handled := false
		for range ch {
			if handled {
				log.Printf("🚨 received second interrupt signal, exiting now")
				os.Exit(1)
			}
			log.Printf("⚠️ received signal, attempting graceful shutdown")
			handled = true
			go fn()
		}
	}()
	return func() {
		signal.Stop(ch)
		close(ch)
	}
}
