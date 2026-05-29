// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package main Siso Workspace namespace wrapper with FUSE running inside namespace.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

var (
	_ = strings.Split
)

func printUsage() {
	fmt.Fprintf(os.Stderr, "Usage:\n")
	fmt.Fprintf(os.Stderr, "  siso-workspace start [-id <ws_id>] [-root_digest <digest>] [RBE Options] [-- <command>]\n")
	fmt.Fprintf(os.Stderr, "  siso-workspace push [-dir <path>] [-fs_state <path>] [RBE Options]\n")
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "child" {
		runChild()
		return
	}

	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "start":
		runStartSubcommand()
	case "push":
		runPushSubcommand()
	default:
		fmt.Fprintf(os.Stderr, "Unknown subcommand: %q\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func runStartSubcommand() {
	startCmd := flag.NewFlagSet("start", flag.ExitOnError)
	var wsID string
	var rootDigest string
	var projectID string
	var credentialHelper = cred.DefaultCredentialHelper()
	var reapiOpt reapi.Option

	var targetWorkingDir string

	startCmd.StringVar(&wsID, "id", "", "workspace ID")
	startCmd.StringVar(&rootDigest, "root_digest", "", "RBE-CAS digest of the root directory tree to mount (format: hash/size_bytes)")
	startCmd.StringVar(&projectID, "project", os.Getenv("SISO_PROJECT"), "cloud project ID. can set by $SISO_PROJECT")
	startCmd.StringVar(&credentialHelper, "credential_helper", credentialHelper, "Siso credential helper (ADC or path)")
	startCmd.StringVar(&targetWorkingDir, "dir", "", "working directory inside /siso/workspace to run the command (relative to /siso/workspace)")

	reapiOpt.RegisterFlags(startCmd, nil)

	err := startCmd.Parse(os.Args[2:])
	if err != nil {
		log.Fatalf("Start: Failed to parse flags: %v", err)
	}

	ctx := context.Background()
	_ = reapiOpt.UpdateProjectID(projectID)

	cmdArgs := startCmd.Args()

	if wsID == "" {
		wsID = generateRandomID()
	}

	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Start: Failed to get home dir: %v", err)
	}
	wsRoot := filepath.Join(home, ".siso", "workspace", wsID)
	if err := os.MkdirAll(wsRoot, 0755); err != nil {
		log.Fatalf("Start: Failed to create workspace root %s: %v", wsRoot, err)
	}

	// 1. Connect to RBE CAS natively on the host as host user (ukai)
	credOpts := cred.AuthOpts(credentialHelper)
	c, err := cred.New(ctx, "https://"+reapiOpt.Address, credOpts)
	if err != nil {
		log.Fatalf("Start: Failed to create credentials: %v", err)
	}
	if err := c.Wait(); err != nil {
		log.Fatalf("Start: Failed to initialize credentials: %v", err)
	}

	reapiClient, err := reapi.New(ctx, c, reapiOpt)
	if err != nil {
		log.Fatalf("Start: Failed to connect to RBE CAS: %v", err)
	}

	log.Println("Start: Initializing REAPI client connection pool...")
	if err := reapiClient.Init(ctx); err != nil {
		log.Fatalf("Start: Failed to initialize REAPI client: %v", err)
	}
	defer reapiClient.Close()

	// 2. Launch the Siso RE-API Proxy in a background goroutine inside the parent process
	proxySocketPath := filepath.Join(wsRoot, "siso-reapi-proxy.sock")
	proxyAddr := "unix://" + proxySocketPath

	log.Printf("Start: Spawning embedded host Siso RE-API proxy at %s...", proxyAddr)
	sisoProxy := reapi.NewProxy(reapiClient, proxyAddr)

	proxyCtx, proxyCancel := context.WithCancel(ctx)
	defer proxyCancel()

	go func() {
		if err := sisoProxy.Serve(proxyCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("Start: Embedded Siso Proxy exited with error: %v", err)
		}
	}()

	// Wait for the proxy unix domain socket to become ready on disk
	log.Println("Start: Waiting for host proxy socket to become ready...")
	proxyReady := false
	for range 50 { // 5 seconds timeout
		if _, err := os.Stat(proxySocketPath); err == nil {
			proxyReady = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !proxyReady {
		log.Fatalf("Start: Timeout waiting for host proxy socket to be created.")
	}
	log.Println("Start: Embedded host Siso proxy is ready and serving plaintext unix socket!")

	uid := os.Getuid()
	gid := os.Getgid()

	args := []string{"child"}
	args = append(args, cmdArgs...)

	cmd := exec.Command("/proc/self/exe", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	// Resolve host username in parent on the host
	var hostUsername string
	husr, err := user.Current()
	if err == nil {
		hostUsername = husr.Username
	} else {
		hostUsername = os.Getenv("USER")
	}
	if hostUsername == "" {
		hostUsername = "ukai"
	}

	// Forward Workspace and RBE configs via env (forwarding proxy socket plaintext!)
	cmd.Env = append(os.Environ(),
		"SISO_WORKSPACE_ID="+wsID,
		"SISO_ROOT_DIGEST="+rootDigest,
		"SISO_REAPI_ADDRESS="+proxyAddr,
		"SISO_REAPI_INSTANCE="+reapiOpt.Instance,
		"RBE_service_no_security="+"true",
		"SISO_HOST_USERNAME="+hostUsername,
		"SISO_WORKSPACE_DIR="+targetWorkingDir,
	)

	// Map ContainerID to 0 (root inside namespace) to enable FUSE and OverlayFS unprivileged mounts
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: uid, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: gid, Size: 1}},
	}

	log.Printf("Parent: Spawning child namespace process for Workspace: %s...", wsID)
	childErr := cmd.Run()

	// Parent Cleanup
	log.Printf("Parent: Cleaning up temporary directories for workspace %s...", wsID)

	pidFile := filepath.Join(wsRoot, "siso-fs.pid")
	if pidBytes, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, err := fmt.Sscanf(string(pidBytes), "%d", &pid); err == nil {
			log.Printf("Parent: Waiting for siso-fs daemon (PID: %d) to exit...", pid)
			for range 50 {
				err := syscall.Kill(pid, 0)
				if err == syscall.ESRCH {
					log.Println("Parent: siso-fs daemon exited.")
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
				log.Printf("Parent: siso-fs daemon (PID: %d) still alive. Force-killing...", pid)
				_ = syscall.Kill(pid, syscall.SIGKILL)
				time.Sleep(100 * time.Millisecond)
			}
		}
	}

	workDir := filepath.Join(wsRoot, "work")
	_ = filepath.WalkDir(workDir, func(path string, d os.DirEntry, err error) error {
		if err == nil {
			_ = os.Chmod(path, 0700)
		}
		return nil
	})

	_ = os.RemoveAll(filepath.Join(wsRoot, "merged"))
	_ = os.RemoveAll(workDir)
	_ = os.RemoveAll(filepath.Join(wsRoot, "lower"))
	_ = os.RemoveAll(filepath.Join(wsRoot, "chroot"))
	_ = os.Remove(filepath.Join(wsRoot, "passwd"))
	_ = os.Remove(filepath.Join(wsRoot, "nsswitch.conf"))
	log.Printf("Parent: Cleanup complete. Local writes preserved at: %s", filepath.Join(wsRoot, "upper"))

	if childErr != nil {
		log.Fatalf("Parent: Child exited with error: %v", childErr)
	}
	log.Println("Parent: Exiting successfully.")
}

func generateRandomID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("ws-%x", b)
}

func runChild() {
	wsID := os.Getenv("SISO_WORKSPACE_ID")
	if wsID == "" {
		log.Fatalf("Child: SISO_WORKSPACE_ID env var not set")
	}

	rootDigest := os.Getenv("SISO_ROOT_DIGEST")
	reapiAddress := os.Getenv("SISO_REAPI_ADDRESS")
	reapiInstance := os.Getenv("SISO_REAPI_INSTANCE")
	credentialHelper := os.Getenv("SISO_CREDENTIAL_HELPER")

	// Inside namespace we run as root (0) which maps to host user (ukai)
	log.Printf("Child: Running inside namespace for Workspace: %s. UID: %d, GID: %d", wsID, os.Getuid(), os.Getgid())

	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Child: Failed to get home dir: %v", err)
	}
	wsRoot := filepath.Join(home, ".siso", "workspace", wsID)
	lowerPath := filepath.Join(wsRoot, "lower")
	upperPath := filepath.Join(wsRoot, "upper")
	workPath := filepath.Join(wsRoot, "work")
	mergedPath := filepath.Join(wsRoot, "merged")
	chrootPath := filepath.Join(wsRoot, "chroot")

	log.Printf("Child: Creating directories in %s...", wsRoot)
	if err := os.MkdirAll(lowerPath, 0755); err != nil {
		log.Fatalf("Child: Failed to create lower dir: %v", err)
	}
	if err := os.MkdirAll(upperPath, 0755); err != nil {
		log.Fatalf("Child: Failed to create upper dir: %v", err)
	}
	if err := os.MkdirAll(workPath, 0755); err != nil {
		log.Fatalf("Child: Failed to create work dir: %v", err)
	}
	if err := os.MkdirAll(mergedPath, 0755); err != nil {
		log.Fatalf("Child: Failed to create merged dir: %v", err)
	}

	// 1. Start the FUSE daemon inside the namespace mounting on lower/
	log.Printf("Child: Starting siso-fs daemon inside namespace...")
	casCache := filepath.Join(home, ".cache", "siso", "cas")

	exePath, err := os.Executable()
	if err != nil {
		log.Fatalf("Child: Failed to get executable path: %v", err)
	}
	sisoFsBin := filepath.Join(filepath.Dir(exePath), "siso-fs")

	// Clean leftover ready file inside child
	readyFile := fmt.Sprintf("/tmp/siso-fs-%s.ready", wsID)
	_ = os.Remove(readyFile)

	fsArgs := []string{
		"--cas_root=" + casCache,
		"--reapi_address=" + reapiAddress,
		"--reapi_instance=" + reapiInstance,
		"--credential_helper=" + credentialHelper,
		"--workspace_id=" + wsID,
		"--upper_dir=" + upperPath,
		"--direct_mount_strict=true", // FUSE direct mount inside namespace (UID 0)
	}
	if rootDigest != "" {
		fsArgs = append(fsArgs, "--root_digest="+rootDigest)
	} else {
		mockCAS := "/tmp/siso_mock_cas"
		fsArgs = append(fsArgs, "--mock_cas="+mockCAS)
	}
	fsArgs = append(fsArgs, lowerPath)

	fuseCmd := exec.Command(sisoFsBin, fsArgs...)
	fuseLogFile, err := os.Create(filepath.Join(wsRoot, "siso-fs.log"))
	if err == nil {
		fuseCmd.Stdout = fuseLogFile
		fuseCmd.Stderr = fuseLogFile
	}

	if err := fuseCmd.Start(); err != nil {
		log.Fatalf("Child: Failed to start siso-fs inside namespace: %v", err)
	}
	log.Printf("Child: siso-fs daemon started inside namespace (PID: %d)", fuseCmd.Process.Pid)

	pidFile := filepath.Join(wsRoot, "siso-fs.pid")
	_ = os.WriteFile(pidFile, fmt.Appendf(nil, "%d", fuseCmd.Process.Pid), 0644)

	// 2. Wait for FUSE mount ready signal
	log.Println("Child: Waiting for siso-fs daemon to signal ready...")
	sleepCount := 0
	for {
		if _, err := os.Stat(readyFile); err == nil {
			log.Println("Child: FUSE mount is ready! (received signal)")
			_ = os.Remove(readyFile)
			break
		}

		// Instantly check if the FUSE daemon process exited unexpectedly on startup!
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(fuseCmd.Process.Pid, &status, syscall.WNOHANG, nil)
		if err == nil && pid > 0 {
			log.Printf("Child: FUSE daemon process exited unexpectedly during startup!")
			logPath := filepath.Join(wsRoot, "siso-fs.log")
			if logBytes, readErr := os.ReadFile(logPath); readErr == nil {
				log.Printf("=== FUSE Daemon Crash Log Start ===")
				fmt.Fprintf(os.Stderr, "%s", string(logBytes))
				log.Printf("=== FUSE Daemon Crash Log End ===")
			}
			log.Fatalf("Child: FUSE daemon crashed on startup. Aborting workspace.")
		}

		sleepCount++
		if sleepCount > 150 { // 15 seconds timeout
			log.Fatalf("Child: Timeout waiting for FUSE mount to be ready")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 3. Mount OverlayFS on mergedPath
	log.Printf("Child: Mounting OverlayFS on %s...", mergedPath)
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,userxattr,index=off,xino=off,volatile", lowerPath, upperPath, workPath)
	err = syscall.Mount("overlay", mergedPath, "overlay", 0, opts)
	if err != nil {
		log.Fatalf("Child: Mount OverlayFS failed: %v", err)
	}
	log.Println("Child: Mount OverlayFS succeeded!")

	// 4. Set up Chroot jail
	log.Printf("Child: Setting up chroot jail in %s...", chrootPath)

	sysDirs := []string{"/bin", "/sbin", "/usr", "/lib", "/lib64", "/etc", "/proc", "/sys", "/dev", "/tmp", "/run"}
	for _, d := range sysDirs {
		if _, err := os.Stat(d); err != nil {
			continue
		}
		target := filepath.Join(chrootPath, d)
		if err := os.MkdirAll(target, 0755); err != nil {
			log.Fatalf("Child: Failed to create chroot target %s: %v", target, err)
		}
		log.Printf("Child: Bind-mounting %s -> %s...", d, target)
		err := syscall.Mount(d, target, "", syscall.MS_BIND|syscall.MS_REC, "")
		if err != nil {
			log.Fatalf("Child: Bind mount failed for %s: %v", d, err)
		}
	}

	// 4.1. Dynamically construct custom /etc/passwd inside jail mapping UID 0 to host user name cosmetically
	username := os.Getenv("SISO_HOST_USERNAME")
	if username != "" {
		passwdBytes, err := os.ReadFile("/etc/passwd")
		if err == nil {
			lines := strings.Split(string(passwdBytes), "\n")
			for i, line := range lines {
				if strings.HasPrefix(line, "root:x:0:0:") {
					lines[i] = fmt.Sprintf("%s:x:0:0:%s in container:%s:/bin/bash", username, username, home)
					break
				}
			}
			customPasswdContent := strings.Join(lines, "\n")
			customPasswdPath := filepath.Join(wsRoot, "passwd")
			err = os.WriteFile(customPasswdPath, []byte(customPasswdContent), 0644)
			if err == nil {
				chrootPasswd := filepath.Join(chrootPath, "etc", "passwd")
				log.Printf("Child: Bind-mounting custom passwd %s -> %s...", customPasswdPath, chrootPasswd)
				err = syscall.Mount(customPasswdPath, chrootPasswd, "", syscall.MS_BIND, "")
				if err != nil {
					log.Printf("Child: Failed to bind-mount custom /etc/passwd: %v", err)
				}
			}

			// Also override /etc/nsswitch.conf to force direct /etc/passwd resolution, bypassing host sssd/nscd daemons
			customNsswitchContent := "passwd: files\ngroup: files\nshadow: files\nhosts: files dns\nnetworks: files\nprotocols: files\nservices: files\nether: files\nrpc: files\n"
			customNsswitchPath := filepath.Join(wsRoot, "nsswitch.conf")
			err = os.WriteFile(customNsswitchPath, []byte(customNsswitchContent), 0644)
			if err == nil {
				chrootNsswitch := filepath.Join(chrootPath, "etc", "nsswitch.conf")
				log.Printf("Child: Bind-mounting custom nsswitch.conf %s -> %s...", customNsswitchPath, chrootNsswitch)
				err = syscall.Mount(customNsswitchPath, chrootNsswitch, "", syscall.MS_BIND, "")
				if err != nil {
					log.Printf("Child: Failed to bind-mount custom /etc/nsswitch.conf: %v", err)
				}
			}
		}
	}

	chrootHome := filepath.Join(chrootPath, home)
	if err := os.MkdirAll(chrootHome, 0755); err != nil {
		log.Fatalf("Child: Failed to create chroot home %s: %v", chrootHome, err)
	}
	log.Printf("Child: Bind-mounting home recursively %s -> %s...", home, chrootHome)
	err = syscall.Mount(home, chrootHome, "", syscall.MS_BIND|syscall.MS_REC, "")
	if err != nil {
		log.Fatalf("Child: Bind mount failed for home %s: %v", home, err)
	}

	chrootWorkspace := filepath.Join(chrootPath, "siso", "workspace")
	if err := os.MkdirAll(chrootWorkspace, 0755); err != nil {
		log.Fatalf("Child: Failed to create chroot workspace %s: %v", chrootWorkspace, err)
	}
	log.Printf("Child: Bind-mounting OverlayFS %s -> %s (/siso/workspace)...", mergedPath, chrootWorkspace)
	err = syscall.Mount(mergedPath, chrootWorkspace, "", syscall.MS_BIND, "")
	if err != nil {
		log.Fatalf("Child: Bind mount failed for /siso/workspace: %v", err)
	}

	// Create placeholder and bind-mount FUSE lowerPath directly inside /siso/workspace/lower
	_ = os.MkdirAll(filepath.Join(upperPath, "lower"), 0755)
	chrootLower := filepath.Join(chrootWorkspace, "lower")
	if err := os.MkdirAll(chrootLower, 0755); err != nil {
		log.Fatalf("Child: Failed to create chroot lower mountpoint %s: %v", chrootLower, err)
	}
	log.Printf("Child: Bind-mounting FUSE lower %s -> %s (/siso/workspace/lower)...", lowerPath, chrootLower)
	err = syscall.Mount(lowerPath, chrootLower, "", syscall.MS_BIND, "")
	if err != nil {
		log.Fatalf("Child: Bind mount failed for /siso/workspace/lower: %v", err)
	}

	// 5. Chroot and Pivot
	log.Printf("Child: Entering chroot jail at %s...", chrootPath)
	if err := syscall.Chroot(chrootPath); err != nil {
		log.Fatalf("Child: Chroot failed: %v", err)
	}

	wsSubDir := os.Getenv("SISO_WORKSPACE_DIR")
	targetWorkingDir := filepath.Join("/siso/workspace", wsSubDir)
	log.Printf("Child: Changing directory to %s...", targetWorkingDir)
	if err := os.Chdir(targetWorkingDir); err != nil {
		log.Fatalf("Child: Failed to chdir to %s inside chroot: %v", targetWorkingDir, err)
	}

	var cmdArgs []string
	if len(os.Args) > 2 {
		cmdArgs = os.Args[2:]
	}
	if len(cmdArgs) == 0 {
		cmdArgs = []string{"/bin/bash"}
	}

	log.Printf("Child: Spawning target command inside jail: %v", cmdArgs)
	shell := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	shell.Stdin = os.Stdin
	shell.Stdout = os.Stdout
	shell.Stderr = os.Stderr
	if err := shell.Run(); err != nil {
		log.Printf("Child: Command exited with error: %v", err)
	}

	// Graceful FUSE shutdown inside namespace
	log.Printf("Child: Sending SIGTERM to siso-fs daemon (PID: %d)...", fuseCmd.Process.Pid)
	_ = fuseCmd.Process.Signal(syscall.SIGTERM)
	log.Println("Child: Exiting namespace process cleanly immediately.")
}

type LocalFile struct {
	path string
}

func (lf LocalFile) Open(ctx context.Context) (io.ReadCloser, error) {
	_ = ctx
	return os.Open(lf.path)
}

func (lf LocalFile) String() string {
	return lf.path
}

func (lf LocalFile) IsLocal() {}

func runPushSubcommand() {
	pushCmd := flag.NewFlagSet("push", flag.ExitOnError)
	var targetRoot string
	var specDir string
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

	// 1. Load Siso FS state (.siso_fs_state) if it exists to pre-populate HashFS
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

	// 2. Walk the filesystem recursively using Siso's native hashfs.FileSystem and standard Go's fs.WalkDir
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

		// Recursively exclude any directory named .git or out
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "out") {
			log.Printf("Push: Skipping excluded directory: %s", path)
			return fs.SkipDir
		}

		// We only collect files and symlinks. Directories are auto-created by merkletree.Set.
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		log.Fatalf("Push: Failed to walk directory via hashfs: %v", err)
	}
	log.Printf("Push: Scanned checkout, found %d files/symlinks to process.", len(files))

	// 3. Call Siso's dynamic parallel resolver to get Merkle tree entries
	log.Printf("Push: Resolving digests in parallel for %d files...", len(files))
	entries, err := hfs.Entries(ctx, absTargetDir, files)
	if err != nil {
		log.Fatalf("Push: Failed to resolve hashfs entries: %v", err)
	}

	log.Println("Push: All file digests successfully resolved!")

	// 4. Populate Merkle Tree
	store := digest.NewStore()
	mt := merkletree.New(store)
	for _, entry := range entries {
		err := mt.Set(entry)
		if err != nil {
			log.Fatalf("Push: Failed to populate merkletree: %v", err)
		}
	}

	// 5. Build Merkle Tree
	log.Println("Push: Compiling Merkle Tree...")
	rootDigest, err := mt.Build(ctx)
	if err != nil {
		log.Fatalf("Push: Failed to build Merkle Tree: %v", err)
	}
	log.Printf("Push: Merkle Tree built successfully! Root Digest: %s", rootDigest)

	// 6. Connect to RBE CAS using Siso reapi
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

	// 7. Upload all missing blobs concurrently to RBE-CAS
	log.Println("Push: Uploading all missing files and Directory protos to RBE-CAS...")
	numUploaded, err := reapiClient.UploadAll(ctx, store)
	if err != nil {
		log.Fatalf("Push: Failed to upload Merkle tree to RBE-CAS: %v", err)
	}
	log.Printf("Push: Upload complete! Concurrently uploaded %d missing blobs to remote RBE-CAS.", numUploaded)

	// 8. Generate and output workspace spec JSON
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
