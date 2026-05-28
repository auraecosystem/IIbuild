// Package main implements Siso Workspace namespace & mount wrapper with chroot support.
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

	// Parent process: parse flags, generate workspace ID, spawn child, and clean up.
	var wsID string
	cmdArgs := os.Args[1:]
	if len(os.Args) > 2 && os.Args[1] == "-id" {
		wsID = os.Args[2]
		cmdArgs = os.Args[3:]
	}
	if wsID == "" {
		wsID = generateRandomID()
	}

	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Parent: Failed to get home dir: %v", err)
	}
	wsRoot := filepath.Join(home, ".siso", "workspace", wsID)

	uid := os.Getuid()
	gid := os.Getgid()

	args := []string{"child"}
	args = append(args, cmdArgs...)

	cmd := exec.Command("/proc/self/exe", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	cmd.Env = append(os.Environ(), "SISO_WORKSPACE_ID="+wsID)

	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: uid, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: gid, Size: 1}},
	}

	log.Printf("Parent: Spawning child in new namespaces with Workspace ID: %s...", wsID)
	childErr := cmd.Run()

	// Parent Cleanup: The child has exited and the namespace is destroyed.
	// All mounts inside the namespace are automatically torn down by the kernel.
	// We can now safely delete the temporary directories from the host.
	log.Printf("Parent: Cleaning up temporary directories for workspace %s...", wsID)

	// 1. Wait for FUSE daemon to exit (using PID written by child)
	pidFile := filepath.Join(wsRoot, "siso-fs.pid")
	if pidBytes, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, err := fmt.Sscanf(string(pidBytes), "%d", &pid); err == nil {
			log.Printf("Parent: Waiting for siso-fs daemon (PID: %d) to exit...", pid)
			for i := 0; i < 50; i++ { // 5 seconds max timeout
				err := syscall.Kill(pid, 0)
				if err == syscall.ESRCH {
					log.Println("Parent: siso-fs daemon exited.")
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			// Force kill if still alive after 5 seconds
			if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
				log.Printf("Parent: siso-fs daemon (PID: %d) still alive. Force-killing...", pid)
				_ = syscall.Kill(pid, syscall.SIGKILL)
				time.Sleep(100 * time.Millisecond)
			}
		}
	}

	// 2. Recursively chmod the work directory so we can delete its restricted subdirs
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
	chrootPath := filepath.Join(wsRoot, "chroot")

	// Create base workspace directories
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

	// Write siso-fs PID to a file so the parent can safely wait for it to exit on host.
	pidFile := filepath.Join(wsRoot, "siso-fs.pid")
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d", fuseCmd.Process.Pid)), 0644); err != nil {
		log.Printf("Child: Failed to write siso-fs PID file: %v", err)
	}

	// Wait for FUSE mount to be ready
	sleepCount := 0
	for {
		if _, err := os.Stat(filepath.Join(lowerPath, "input.txt")); err == nil {
			log.Println("Child: FUSE mount is ready!")
			break
		}
		sleepCount++
		if sleepCount > 20 {
			log.Fatalf("Child: Timeout waiting for FUSE mount to be ready")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Mount OverlayFS on mergedPath
	log.Printf("Child: Mounting OverlayFS on %s...", mergedPath)
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,userxattr,index=off,xino=off,volatile", lowerPath, upperPath, workPath)
	err = syscall.Mount("overlay", mergedPath, "overlay", 0, opts)
	if err != nil {
		log.Fatalf("Child: Mount OverlayFS failed: %v", err)
	}
	log.Println("Child: Mount OverlayFS succeeded!")

	// Set up the Chroot jail environment to expose /siso/workspace
	log.Printf("Child: Setting up chroot jail in %s...", chrootPath)

	// 1. Bind mount system directories so commands can run inside chroot
	sysDirs := []string{"/bin", "/sbin", "/usr", "/lib", "/lib64", "/etc", "/proc", "/sys", "/dev", "/tmp", "/run"}
	for _, d := range sysDirs {
		if _, err := os.Stat(d); err != nil {
			continue // Skip directories that don't exist (e.g., /lib64)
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

	// 2. Bind mount user's home directory to preserve developer settings and tools
	chrootHome := filepath.Join(chrootPath, home)
	if err := os.MkdirAll(chrootHome, 0755); err != nil {
		log.Fatalf("Child: Failed to create chroot home %s: %v", chrootHome, err)
	}
	log.Printf("Child: Bind-mounting home %s -> %s...", home, chrootHome)
	err = syscall.Mount(home, chrootHome, "", syscall.MS_BIND|syscall.MS_REC, "")
	if err != nil {
		log.Fatalf("Child: Bind mount failed for home %s: %v", home, err)
	}

	// 3. Expose merged OverlayFS as /siso/workspace inside the chroot jail
	chrootWorkspace := filepath.Join(chrootPath, "siso", "workspace")
	if err := os.MkdirAll(chrootWorkspace, 0755); err != nil {
		log.Fatalf("Child: Failed to create chroot workspace %s: %v", chrootWorkspace, err)
	}
	log.Printf("Child: Bind-mounting OverlayFS %s -> %s (/siso/workspace)...", mergedPath, chrootWorkspace)
	err = syscall.Mount(mergedPath, chrootWorkspace, "", syscall.MS_BIND, "")
	if err != nil {
		log.Fatalf("Child: Bind mount failed for /siso/workspace: %v", err)
	}

	// 4. Chroot into jail
	log.Printf("Child: Entering chroot jail at %s...", chrootPath)
	if err := syscall.Chroot(chrootPath); err != nil {
		log.Fatalf("Child: Chroot failed: %v", err)
	}

	// 5. Change directory to /siso/workspace
	log.Println("Child: Changing directory to /siso/workspace...")
	if err := os.Chdir("/siso/workspace"); err != nil {
		log.Fatalf("Child: Failed to chdir to /siso/workspace inside chroot: %v", err)
	}

	// Determine command to run (default to bash)
	var cmdArgs []string
	if len(os.Args) > 2 {
		cmdArgs = os.Args[2:]
	}
	if len(cmdArgs) == 0 {
		cmdArgs = []string{"/bin/bash"}
	}

	log.Printf("Child: Spawning command inside jail: %v", cmdArgs)
	shell := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	shell.Stdin = os.Stdin
	shell.Stdout = os.Stdout
	shell.Stderr = os.Stderr
	if err := shell.Run(); err != nil {
		log.Printf("Child: Command exited with error: %v", err)
	}

	// Shut down FUSE daemon gracefully on exit.
	// We only send SIGTERM and do NOT wait inside the child, because OverlayFS
	// mount and bind mounts inside the chroot are still holding FUSE lower/ busy.
	// Exiting the child immediately allows the kernel to dismantle the Mount
	// namespace, which instantly unmounts all active layers and breaks the
	// busy deadlock! The parent process will wait for the FUSE daemon to exit on host.
	log.Printf("Child: Sending SIGTERM to siso-fs daemon (PID: %d)...", fuseCmd.Process.Pid)
	if err := fuseCmd.Process.Signal(syscall.SIGTERM); err != nil {
		log.Printf("Child: Failed to send SIGTERM to siso-fs: %v", err)
	}
	log.Println("Child: Exiting namespace process immediately.")
}
