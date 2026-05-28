// Package main implements a prototype for Siso Workspace namespace & mount wrapper.
package main

import (
	"crypto/rand"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "child" {
		runChild()
		return
	}

	// Parent process: parse flags, generate workspace ID, and spawn child.
	var wsID string
	cmdArgs := os.Args[1:]
	if len(os.Args) > 2 && os.Args[1] == "-id" {
		wsID = os.Args[2]
		cmdArgs = os.Args[3:]
	}
	if wsID == "" {
		wsID = generateRandomID()
	}

	uid := os.Getuid()
	gid := os.Getgid()

	args := []string{"child"}
	args = append(args, cmdArgs...)

	cmd := exec.Command("/proc/self/exe", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	// Set workspace ID and parent environment
	cmd.Env = append(os.Environ(), "SISO_WORKSPACE_ID="+wsID)

	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: uid, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: gid, Size: 1}},
	}

	log.Printf("Parent: Spawning child in new namespaces with Workspace ID: %s...", wsID)
	if err := cmd.Run(); err != nil {
		log.Fatalf("Parent: Child failed: %v", err)
	}
	log.Println("Parent: Child exited. Exiting.")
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

	log.Printf("Child: Running inside namespace for Workspace: %s. UID: %d, GID: %d", wsID, os.Getuid(), os.Getgid())

	// Resolve workspace directories
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Child: Failed to get home dir: %v", err)
	}
	wsRoot := filepath.Join(home, ".siso", "workspace", wsID)
	lowerPath := filepath.Join(wsRoot, "lower")
	upperPath := filepath.Join(wsRoot, "upper")
	workPath := filepath.Join(wsRoot, "work")
	mergedPath := filepath.Join(wsRoot, "merged")

	// Create directories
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

	// Start the FUSE daemon inside the namespace mounting on lower/
	log.Printf("Child: Starting siso-fs daemon inside namespace...")
	casCache := filepath.Join(home, ".cache", "siso", "cas")
	mockCAS := "/tmp/siso_mock_cas"

	exePath, err := os.Executable()
	if err != nil {
		log.Fatalf("Child: Failed to get executable path: %v", err)
	}
	sisoFsBin := filepath.Join(filepath.Dir(exePath), "siso-fs")

	fuseCmd := exec.Command(sisoFsBin, "--cas_root="+casCache, "--mock_cas="+mockCAS, lowerPath)
	fuseLogFile, err := os.Create(filepath.Join(wsRoot, "siso-fs.log"))
	if err != nil {
		log.Printf("Child: Failed to create siso-fs log file: %v", err)
	} else {
		fuseCmd.Stdout = fuseLogFile
		fuseCmd.Stderr = fuseLogFile
	}

	if err := fuseCmd.Start(); err != nil {
		log.Fatalf("Child: Failed to start siso-fs: %v", err)
	}
	log.Printf("Child: siso-fs daemon started (PID: %d)", fuseCmd.Process.Pid)

	// Wait for FUSE mount to be ready
	sleepCount := 0
	for {
		// We can check if Mount works or just poll if mountpoint is active.
		// 'mountpoint -q <dir>' is a good check, but we can also check if we can stat lower/input.txt
		if _, err := os.Stat(filepath.Join(lowerPath, "input.txt")); err == nil {
			log.Println("Child: FUSE mount is ready!")
			break
		}
		sleepCount++
		if sleepCount > 20 { // 2 seconds timeout
			log.Fatalf("Child: Timeout waiting for FUSE mount to be ready")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Mount OverlayFS
	log.Printf("Child: Mounting OverlayFS on %s...", mergedPath)
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,userxattr,index=off,xino=off,volatile", lowerPath, upperPath, workPath)
	err = syscall.Mount("overlay", mergedPath, "overlay", 0, opts)
	if err != nil {
		log.Fatalf("Child: Mount OverlayFS failed: %v", err)
	}
	log.Println("Child: Mount OverlayFS succeeded!")

	// chdir to merged/
	if err := os.Chdir(mergedPath); err != nil {
		log.Fatalf("Child: Failed to chdir to merged: %v", err)
	}

	// Determine command to run (default to bash)
	var cmdArgs []string
	if len(os.Args) > 2 {
		cmdArgs = os.Args[2:]
	}
	if len(cmdArgs) == 0 {
		cmdArgs = []string{"/bin/bash"}
	}

	log.Printf("Child: Spawning command: %v", cmdArgs)
	shell := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	shell.Stdin = os.Stdin
	shell.Stdout = os.Stdout
	shell.Stderr = os.Stderr
	if err := shell.Run(); err != nil {
		log.Printf("Child: Command exited with error: %v", err)
	}

	// Cleanup on exit
	log.Printf("Child: Cleaning up workspace %s...", wsRoot)
	if err := os.Chdir(home); err != nil {
		log.Printf("Child: Failed to chdir to home: %v", err)
	}

	log.Printf("Child: Unmounting OverlayFS %s...", mergedPath)
	if err := syscall.Unmount(mergedPath, 0); err != nil {
		log.Printf("Child: Unmount OverlayFS failed: %v", err)
	}

	log.Printf("Child: Terminating siso-fs daemon (PID: %d)...", fuseCmd.Process.Pid)
	if err := fuseCmd.Process.Signal(syscall.SIGTERM); err != nil {
		log.Printf("Child: Failed to send SIGTERM to siso-fs: %v", err)
	}
	// Wait for FUSE daemon to exit and unmount lowerPath
	if err := fuseCmd.Wait(); err != nil {
		log.Printf("Child: siso-fs exited with error: %v", err)
	}

	// Clean up temporary directories, preserve 'upper' for verification.
	_ = os.RemoveAll(mergedPath)
	_ = os.RemoveAll(workPath)
	_ = os.RemoveAll(lowerPath)
	log.Printf("Child: Workspace cleaned up. Local writes preserved at: %s", upperPath)
}
