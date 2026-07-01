// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Binary siso-workspace is a tool to coordinate siso workspace.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

func printUsage() {
	fmt.Fprintf(os.Stderr, "Usage:\n")
	fmt.Fprintf(os.Stderr, "  siso-workspace clone [--local_dir=<dir> | --root_digest=<digest>] [-project <project>] [RBE Options] <dest_dir>\n")
	fmt.Fprintf(os.Stderr, "  siso-workspace delete <dest_dir>\n")
	fmt.Fprintf(os.Stderr, "  siso-workspace push [-root <path>] [-dir <path>] [-fs_state <path>] [RBE Options]\n")
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "clone":
		runCloneSubcommand()
	case "delete":
		runDeleteSubcommand()
	case "push":
		runPushSubcommand()
	default:
		fmt.Fprintf(os.Stderr, "Unknown subcommand: %q\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func generateIDFromPath(path string) string {
	h := sha256.Sum256([]byte(path))
	return hex.EncodeToString(h[:])[:8]
}

func runCloneSubcommand() {
	cloneCmd := flag.NewFlagSet("clone", flag.ExitOnError)
	var projectID string
	var credentialHelper = cred.DefaultCredentialHelper()
	var reapiOpt reapi.Option
	var localDir string
	var rootDigest string

	cloneCmd.StringVar(&projectID, "project", os.Getenv("SISO_PROJECT"), "cloud project ID. can set by $SISO_PROJECT")
	cloneCmd.StringVar(&credentialHelper, "credential_helper", credentialHelper, "Siso credential helper (ADC or path)")
	cloneCmd.StringVar(&localDir, "local_dir", "", "path to the local checkout directory to mirror (Layer 2 localLower)")
	cloneCmd.StringVar(&rootDigest, "root_digest", "", "RBE-CAS digest of the root directory tree to mount (format: hash/size_bytes)")
	reapiOpt.RegisterFlags(cloneCmd, nil)

	err := cloneCmd.Parse(os.Args[2:])
	if err != nil {
		log.Fatalf("Clone: Failed to parse flags: %v", err)
	}
	_ = reapiOpt.UpdateProjectID(projectID)

	if localDir == "" && rootDigest == "" {
		fmt.Fprintf(os.Stderr, "Error: either --local_dir or --root_digest must be specified.\n")
		fmt.Fprintf(os.Stderr, "Usage: siso-workspace clone [--local_dir=<dir> | --root_digest=<digest>] <dest_dir>\n")
		os.Exit(1)
	}
	if localDir != "" && rootDigest != "" {
		fmt.Fprintf(os.Stderr, "Error: --local_dir and --root_digest are mutually exclusive.\n")
		os.Exit(1)
	}

	args := cloneCmd.Args()
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "Usage: siso-workspace clone [--local_dir=<dir> | --root_digest=<digest>] <dest_dir>\n")
		os.Exit(1)
	}

	destDir, err := filepath.Abs(args[0])
	if err != nil {
		log.Fatalf("Clone: Failed to resolve absolute path of dest_dir: %v", err)
	}
	fi, err := os.Lstat(destDir)
	if err != nil {
		log.Fatalf("Clone: Failed to access dest_dir %q: %v", destDir, err)
	}
	if !fi.IsDir() {
		log.Fatalf("Clone: dest_dir %q is not directory", destDir)
	}

	var absLocalDir string
	if localDir != "" {
		absLocalDir, err = filepath.Abs(localDir)
		if err != nil {
			log.Fatalf("Clone: Failed to resolve absolute path of local_dir: %v", err)
		}
	}

	wsID := "ws-" + generateIDFromPath(destDir)
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Clone: Failed to get home dir: %v", err)
	}

	// Create private upper RW directory for Layer 1
	upperDir := filepath.Join(home, ".siso", "workspace", wsID, "upper")
	if err := os.MkdirAll(upperDir, 0755); err != nil {
		log.Fatalf("Clone: Failed to create upper directory %s: %v", upperDir, err)
	}

	exePath, err := os.Executable()
	if err != nil {
		log.Fatalf("Clone: Failed to get executable path: %v", err)
	}
	sisoFsBin := filepath.Join(filepath.Dir(exePath), "siso-vfs")

	readyFile := fmt.Sprintf("/tmp/siso-vfs-%s.ready", wsID)
	_ = os.Remove(readyFile)

	// Compile FUSE daemon arguments
	fsArgs := []string{
		"--cas_root=" + filepath.Join(home, ".cache", "siso", "cas"),
		"--upper_dir=" + upperDir,
		"--workspace_id=" + wsID,
		"--direct_mount_strict=false",
	}
	if absLocalDir != "" {
		fsArgs = append(fsArgs, "--local_lower_dir="+absLocalDir)
	}
	if rootDigest != "" {
		fsArgs = append(fsArgs, "--root_digest="+rootDigest)
	}

	if reapiOpt.Address != "" {
		fsArgs = append(fsArgs, "--reapi_address="+reapiOpt.Address)
	}
	if reapiOpt.Instance != "" {
		fsArgs = append(fsArgs, "--reapi_instance="+reapiOpt.Instance)
	}
	fsArgs = append(fsArgs, "--credential_helper="+credentialHelper)
	wsLogDir := filepath.Join(home, ".siso", "workspace", wsID)
	_ = os.MkdirAll(wsLogDir, 0755)
	fsArgs = append(fsArgs, "--log_file="+filepath.Join(wsLogDir, "siso-vfs.log"))
	fsArgs = append(fsArgs, "--fuse_debug")
	fsArgs = append(fsArgs, destDir)

	log.Printf("Clone: Spawning siso-vfs daemon natively on host mountpoint: %s...", destDir)

	fuseLogFile, err := os.Create(filepath.Join(wsLogDir, "siso-vfs.log"))
	if err != nil {
		log.Fatalf("Clone: Failed to create FUSE log: %v", err)
	}

	fuseCmd := exec.Command(sisoFsBin, fsArgs...)
	fuseCmd.Stdout = fuseLogFile
	fuseCmd.Stderr = fuseLogFile
	fuseCmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	if err := fuseCmd.Start(); err != nil {
		log.Fatalf("Clone: Failed to start siso-vfs daemon: %v", err)
	}

	pidFile := filepath.Join(wsLogDir, "siso-vfs.pid")
	_ = os.WriteFile(pidFile, fmt.Appendf(nil, "%d", fuseCmd.Process.Pid), 0644)

	log.Println("Clone: Waiting for FUSE mount to become ready...")
	ready := false
	var endpointStr string
	for range 150 {
		if _, err := os.ReadFile(readyFile); err == nil {
			ready = true
			buf, err := os.ReadFile(filepath.Join(destDir, ".siso_vfs_endpoint"))
			if err == nil {
				endpointStr = string(buf)
			}
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		log.Fatalf("Clone: Timeout waiting for FUSE mount ready signal. Check logs at: %s/siso-vfs.log", wsLogDir)
	}

	log.Printf("Clone: FUSE union workspace cloned successfully at: %s", destDir)
	if endpointStr != "" {
		log.Printf("Clone: siso-vfs gRPC endpoint is active at %s", endpointStr)
	}
}

func runDeleteSubcommand() {
	deleteCmd := flag.NewFlagSet("delete", flag.ExitOnError)
	err := deleteCmd.Parse(os.Args[2:])
	if err != nil {
		log.Fatalf("Delete: Failed to parse flags: %v", err)
	}

	args := deleteCmd.Args()
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "Usage: siso-workspace delete <dest_dir>\n")
		os.Exit(1)
	}

	destDir, err := filepath.Abs(args[0])
	if err != nil {
		log.Fatalf("Delete: Failed to resolve absolute path of dest_dir: %v", err)
	}

	wsID := "ws-" + generateIDFromPath(destDir)
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Delete: Failed to get home dir: %v", err)
	}
	wsLogDir := filepath.Join(home, ".siso", "workspace", wsID)

	log.Printf("Delete: Unmounting FUSE mountpoint on host: %s...", destDir)
	unmountCmd := exec.Command("fusermount3", "-u", destDir)
	if err := unmountCmd.Run(); err != nil {
		log.Printf("Delete: Warning: fusermount3 failed (perhaps already unmounted): %v", err)
		_ = exec.Command("fusermount", "-u", destDir).Run()
	}

	pidFile := filepath.Join(wsLogDir, "siso-vfs.pid")
	if data, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, err := fmt.Sscanf(string(data), "%d", &pid); err == nil {
			if proc, err := os.FindProcess(pid); err == nil {
				_ = proc.Kill()
			}
		}
	}

	_ = os.RemoveAll(wsLogDir)
	log.Printf("Delete: Workspace %s unmounted and cleaned up successfully.", wsID)
}

func runPushSubcommand() {
	pushCmd := flag.NewFlagSet("push", flag.ExitOnError)
	var targetRoot = "."
	var specDir = "src"
	var projectID string
	var credentialHelper = cred.DefaultCredentialHelper()
	var reapiOpt reapi.Option
	var hfsOpt hashfs.Option

	pushCmd.StringVar(&targetRoot, "root", ".", "local checkout directory to capture and push (defaults to current directory)")
	pushCmd.StringVar(&specDir, "dir", "src", "custom workspace directory path to write inside the generated workspace spec JSON")
	pushCmd.StringVar(&projectID, "project", os.Getenv("SISO_PROJECT"), "cloud project ID. can be set by $SISO_PROJECT")
	pushCmd.StringVar(&credentialHelper, "credential_helper", credentialHelper, "Siso credential helper (ADC or path)")

	hfsOpt.RegisterFlags(pushCmd)
	reapiOpt.RegisterFlags(pushCmd, nil)

	err := pushCmd.Parse(os.Args[2:])
	if err != nil {
		log.Fatalf("Push: Failed to parse flags: %v", err)
	}

	_ = reapiOpt.UpdateProjectID(projectID)

	ctx := context.Background()
	absTargetDir, err := filepath.Abs(targetRoot)
	if err != nil {
		log.Fatalf("Push: Failed to resolve absolute target path: %v", err)
	}
	log.Printf("Push: Target directory: %s", absTargetDir)

	hfs, err := hashfs.New(ctx, hfsOpt)
	if err != nil {
		log.Fatalf("Push: Failed to initialize HashFS: %v", err)
	}
	if _, err := os.Stat(hfsOpt.StateFile); err == nil {
		log.Printf("Push: Loading Siso FS state from %s...", hfsOpt.StateFile)
		state, err := hashfs.Load(ctx, hfsOpt)
		if err != nil {
			log.Fatalf("Push: Failed to load state: %v", err)
		}
		err = hfs.SetState(ctx, state)
		if err != nil {
			log.Fatalf("Push: Failed to populate state into HashFS: %v", err)
		}
		log.Println("Push: Successfully loaded state into HashFS!")
	} else {
		log.Println("Push: No .siso_fs_state found, full dynamic disk hashing fallback enabled.")
	}
	log.Println("Push: Waiting for hashfs ready")
	hfs.WaitReady(ctx)

	fsys := hfs.FileSystem(ctx, absTargetDir)
	var files []string

	log.Println("Push: Walking filesystem to collect files and symlinks...")
	err = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == "." {
			return nil
		}

		// Skip any directory named ".git" or ".repo" anywhere in the tree.
		// For "out", only skip the top-level build output directories (e.g. "out" or "src/out")
		// to preserve nested "out" directories inside source tree (e.g. third_party/node/node_modules/fast-glob/out).
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".repo" || path == "out" || path == "src/out") {
			log.Printf("Push: Skipping excluded directory: %s", path)
			return fs.SkipDir
		}

		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		log.Fatalf("Push: Failed to walk directory via hashfs: %v", err)
	}
	log.Printf("Push: Scanned checkout, found %d files/symlinks to process.", len(files))

	log.Printf("Push: Resolving digests in parallel for %d files...", len(files))
	entries, err := hfs.Entries(ctx, absTargetDir, files)
	if err != nil {
		log.Fatalf("Push: Failed to resolve hashfs entries: %v", err)
	}

	log.Println("Push: All file digests successfully resolved!")

	store := digest.NewStore()
	mt := merkletree.New(store)
	for _, entry := range entries {
		err := mt.Set(entry)
		if err != nil {
			log.Fatalf("Push: Failed to populate merkletree: %v", err)
		}
	}

	log.Println("Push: Compiling Merkle Tree...")
	rootDigest, err := mt.Build(ctx)
	if err != nil {
		log.Fatalf("Push: Failed to build Merkle Tree: %v", err)
	}
	log.Printf("Push: Merkle Tree built successfully! Root Digest: %s", rootDigest)

	log.Printf("Push: Connecting to RBE API: %s (Instance: %s) using helper: %s...", reapiOpt.Address, reapiOpt.Instance, credentialHelper)
	credOpts := cred.AuthOpts(credentialHelper)
	c, err := cred.New(ctx, "https://"+reapiOpt.Address, credOpts)
	if err != nil {
		log.Fatalf("Push: Failed to create credentials: %v", err)
	}
	if err := c.Wait(); err != nil {
		log.Fatalf("Push: Failed to initialize credentials: %v", err)
	}

	reapiClient, err := reapi.New(ctx, c, reapiOpt)
	if err != nil {
		log.Fatalf("Push: Failed to connect to RBE CAS: %v", err)
	}

	log.Println("Push: Initializing REAPI client connection pool...")
	if err := reapiClient.Init(ctx); err != nil {
		log.Fatalf("Push: Failed to initialize REAPI client: %v", err)
	}

	log.Println("Push: Uploading all missing files and Directory protos to RBE-CAS...")
	numUploaded, err := reapiClient.UploadAll(ctx, store)
	if err != nil {
		log.Fatalf("Push: Failed to upload Merkle tree to RBE-CAS: %v", err)
	}
	log.Printf("Push: Upload complete! Concurrently uploaded %d missing blobs to remote RBE-CAS.", numUploaded)

	spec := map[string]string{
		"tree": rootDigest.String(),
		"dir":  specDir,
	}
	specBytes, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		log.Fatalf("Push: Failed to marshal workspace spec: %v", err)
	}

	log.Println("Push: Workspace Spec generated successfully:")
	fmt.Println(string(specBytes))
}
