// Package main Siso Workspace namespace wrapper with RBE flag forwarding.
package main

import (
	"crypto/rand"
	"flag"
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

	// Parent process: parse RBE and workspace flags, forward them to child.
	fs := flag.NewFlagSet("siso-workspace", flag.ExitOnError)
	var wsID string
	var rootDigest string
	var reapiAddress string
	var reapiInstance string
	var credentialHelper string

	fs.StringVar(&wsID, "id", "", "workspace ID")
	fs.StringVar(&rootDigest, "root_digest", "", "RBE-CAS digest of the root directory tree to mount (format: hash/size_bytes)")
	fs.StringVar(&reapiAddress, "reapi_address", "remotebuildexecution.googleapis.com:443", "RBE CAS API address")
	fs.StringVar(&reapiInstance, "reapi_instance", "projects/rbe-chrome-untrusted/instances/default_instance", "RBE instance name")
	fs.StringVar(&credentialHelper, "credential_helper", "google-application-default", "Siso credential helper (ADC or path)")

	err := fs.Parse(os.Args[1:])
	if err != nil {
		log.Fatalf("Parent: Failed to parse flags: %v", err)
	}

	cmdArgs := fs.Args()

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

	// Forward RBE and workspace configs via environment variables to child
	cmd.Env = append(os.Environ(),
		"SISO_WORKSPACE_ID="+wsID,
		"SISO_ROOT_DIGEST="+rootDigest,
		"SISO_REAPI_ADDRESS="+reapiAddress,
		"SISO_REAPI_INSTANCE="+reapiInstance,
		"SISO_CREDENTIAL_HELPER="+credentialHelper,
	)

	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: uid, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: gid, Size: 1}},
	}

	log.Printf("Parent: Spawning child in new namespaces with Workspace ID: %s...", wsID)
	childErr := cmd.Run()

	// Parent Cleanup
	log.Printf("Parent: Cleaning up temporary directories for workspace %s...", wsID)

	pidFile := filepath.Join(wsRoot, "siso-fs.pid")
	if pidBytes, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, err := fmt.Sscanf(string(pidBytes), "%d", &pid); err == nil {
			log.Printf("Parent: Waiting for siso-fs daemon (PID: %d) to exit...", pid)
			for i := 0; i < 50; i++ {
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

	// Start the FUSE daemon inside the namespace mounting on lower/
	log.Printf("Child: Starting siso-fs daemon inside namespace...")

	// Clean up any leftover ready file from previous failed runs to avoid sync races
	readyFile := fmt.Sprintf("/tmp/siso-fs-%s.ready", wsID)
	_ = os.Remove(readyFile)

	casCache := filepath.Join(home, ".cache", "siso", "cas")

	exePath, err := os.Executable()
	if err != nil {
		log.Fatalf("Child: Failed to get executable path: %v", err)
	}
	sisoFsBin := filepath.Join(filepath.Dir(exePath), "siso-fs")

	fsArgs := []string{
		"--cas_root=" + casCache,
		"--reapi_address=" + reapiAddress,
		"--reapi_instance=" + reapiInstance,
		"--credential_helper=" + credentialHelper,
		"--workspace_id=" + wsID,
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

	pidFile := filepath.Join(wsRoot, "siso-fs.pid")
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d", fuseCmd.Process.Pid)), 0644); err != nil {
		log.Printf("Child: Failed to write siso-fs PID file: %v", err)
	}

	// Wait for FUSE mount to be ready by polling the ready file signaled by siso-fs on tree construction completion
	log.Println("Child: Waiting for siso-fs daemon to signal ready...")
	sleepCount := 0
	for {
		if _, err := os.Stat(readyFile); err == nil {
			log.Println("Child: FUSE mount is ready! (received signal)")
			_ = os.Remove(readyFile) // Clean up
			break
		}
		sleepCount++
		if sleepCount > 3000 { // 300 seconds (5 minutes) timeout for large dynamic CAS trees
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

	// Set up Chroot jail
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

	chrootHome := filepath.Join(chrootPath, home)
	if err := os.MkdirAll(chrootHome, 0755); err != nil {
		log.Fatalf("Child: Failed to create chroot home %s: %v", chrootHome, err)
	}
	log.Printf("Child: Bind-mounting home %s -> %s...", home, chrootHome)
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

	// Chroot
	log.Printf("Child: Entering chroot jail at %s...", chrootPath)
	if err := syscall.Chroot(chrootPath); err != nil {
		log.Fatalf("Child: Chroot failed: %v", err)
	}

	log.Println("Child: Changing directory to /siso/workspace...")
	if err := os.Chdir("/siso/workspace"); err != nil {
		log.Fatalf("Child: Failed to chdir to /siso/workspace inside chroot: %v", err)
	}

	var cmdArgs []string
	if len(os.Args) > 2 {
		// The parent forwarded the dynamic target command arguments starting after "child"
		// But wait, in parent we appended the target command to os.Args.
		// Since "child" is at os.Args[1], the dynamic command args start at os.Args[2]!
		// Yes, this is correct!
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

	// Graceful shutdown
	log.Printf("Child: Sending SIGTERM to siso-fs daemon (PID: %d)...", fuseCmd.Process.Pid)
	if err := fuseCmd.Process.Signal(syscall.SIGTERM); err != nil {
		log.Printf("Child: Failed to send SIGTERM to siso-fs: %v", err)
	}
	log.Println("Child: Exiting namespace process immediately.")
}
