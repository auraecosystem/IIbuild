// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Binary sitc manages virtual workspaces: clone, delete and push.
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/reapi"

	"go.chromium.org/build/sitc/internal/workspace"
)

func printUsage() {
	fmt.Fprintf(os.Stderr, "Usage:\n")
	fmt.Fprintf(os.Stderr, "  sitc clone [--local_dir=<dir> | --root_digest=<digest>] [-project <project>] [RBE Options] <dest_dir>\n")
	fmt.Fprintf(os.Stderr, "  sitc delete <dest_dir>\n")
	fmt.Fprintf(os.Stderr, "  sitc push [-root <path>] [-dir <path>] [-fs_state <path>] [RBE Options]\n")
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

// reapiDaemonFlags pins the child connection to the values resolved by the
// parent instead of letting the child apply its environment-derived defaults.
func reapiDaemonFlags(opt reapi.Option) []string {
	return []string{
		"--reapi_address=" + opt.Address,
		"--reapi_cas_address=" + opt.CASAddress,
		"--reapi_instance=" + opt.Instance,
		fmt.Sprintf("--reapi_insecure=%v", opt.Insecure),
		"--reapi_tls_client_auth_cert=" + opt.TLSClientAuthCert,
		"--reapi_tls_client_auth_key=" + opt.TLSClientAuthKey,
		"--reapi_tls_ca_cert=" + opt.TLSCACert,
		"--reapi_digest_function=" + opt.DigestFunction,
	}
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
	prefetchTree := cloneCmd.Bool("prefetch_tree", true, "let the sitc-vfs daemon warm the shared blob cache by walking the remote tree in the background")
	prefetchMaxFileSize := cloneCmd.Int64("prefetch_max_file_size", 0, "skip prefetching blobs larger than this many bytes; they are fetched on demand instead (0 = no limit)")
	casMaxBytes := cloneCmd.Int64("cas_max_bytes", 0, "let the sitc-vfs daemon shrink the local blob cache below this size at startup (0 = no GC)")
	logLevel := cloneCmd.String("log_level", "info", "log level of the sitc-vfs daemon")
	pprofAddr := cloneCmd.String("pprof_addr", "", "serve pprof of the sitc-vfs daemon on this address (e.g. localhost:6161); disabled when empty")
	logFile := cloneCmd.String("log_file", "", "write the sitc-vfs daemon log here; defaults to a file in the workspace metadata directory, which sitc delete removes along with it")
	reapiOpt.RegisterFlags(cloneCmd, nil)

	err := cloneCmd.Parse(os.Args[2:])
	if err != nil {
		log.Fatalf("Clone: Failed to parse flags: %v", err)
	}
	_ = reapiOpt.UpdateProjectID(projectID)

	if localDir == "" && rootDigest == "" {
		fmt.Fprintf(os.Stderr, "Error: either --local_dir or --root_digest must be specified.\n")
		fmt.Fprintf(os.Stderr, "Usage: sitc clone [--local_dir=<dir> | --root_digest=<digest>] <dest_dir>\n")
		os.Exit(1)
	}
	if localDir != "" && rootDigest != "" {
		fmt.Fprintf(os.Stderr, "Error: --local_dir and --root_digest are mutually exclusive.\n")
		os.Exit(1)
	}

	args := cloneCmd.Args()
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "Usage: sitc clone [--local_dir=<dir> | --root_digest=<digest>] <dest_dir>\n")
		os.Exit(1)
	}

	destDir, err := filepath.Abs(args[0])
	if err != nil {
		log.Fatalf("Clone: Failed to resolve absolute path of dest_dir: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Clone: Failed to get home dir: %v", err)
	}
	wsLogDir := workspace.Dir(home, destDir)
	wsID := filepath.Base(wsLogDir)

	canonicalDest, err := canonicalize(destDir)
	if err != nil {
		log.Fatalf("Clone: %v", err)
	}
	lock, err := acquireWorkspaceLock(home, canonicalDest)
	if err != nil {
		log.Fatalf("Clone: %v", err)
	}
	defer lock.Close()

	var absLocalDir string
	if localDir != "" {
		absLocalDir, err = filepath.Abs(localDir)
		if err != nil {
			log.Fatalf("Clone: Failed to resolve absolute path of local_dir: %v", err)
		}
		// A missing or non-directory local_dir must fail loudly. Otherwise
		// the daemon mounts, treats lower-layer read errors as an empty
		// tree, and clone reports success with an empty workspace.
		li, err := os.Stat(absLocalDir)
		if err != nil {
			log.Fatalf("Clone: Failed to access local_dir %q: %v", absLocalDir, err)
		}
		if !li.IsDir() {
			log.Fatalf("Clone: local_dir %q is not a directory", absLocalDir)
		}
	}

	// Atomically create fresh metadata, or validate and quiesce a recoverable
	// V2 workspace for this exact lexical and canonical destination.
	fresh := false
	switch err := os.Mkdir(wsLogDir, 0755); {
	case err == nil:
		fresh = true
		if _, _, mounted, mountErr := mountInfo(canonicalDest); mountErr != nil {
			_ = os.RemoveAll(wsLogDir)
			log.Fatalf("Clone: cannot read mount table: %v", mountErr)
		} else if mounted {
			_ = os.RemoveAll(wsLogDir)
			log.Fatalf("Clone: %s is mounted without matching V2 owner metadata; refusing.", canonicalDest)
		}
	case errors.Is(err, os.ErrExist):
		rec, readErr := readOwnerRecord(wsLogDir)
		if readErr != nil {
			log.Fatalf("Clone: existing workspace metadata at %s has no valid V2 owner; manual cleanup is required: %v", wsLogDir, readErr)
		}
		if err := validateOwnerRecord(rec, destDir, canonicalDest); err != nil {
			log.Fatalf("Clone: existing workspace owner does not match this destination; manual cleanup is required: %v", err)
		}
		mounted, err := inspectOwnedMount(rec, defaultLifecycleOps())
		if err != nil {
			log.Fatalf("Clone: refusing workspace recovery: %v", err)
		}
		live, err := daemonGroupLive(rec)
		if err != nil {
			log.Fatalf("Clone: cannot prove the recorded daemon state: %v", err)
		}
		if mounted && live {
			log.Fatalf("Clone: workspace %s is live and mounted; run sitc delete first.", wsID)
		}
		if err := quiesceWorkspace(rec, defaultLifecycleOps()); err != nil {
			log.Fatalf("Clone: failed to quiesce recoverable workspace; metadata was preserved: %v", err)
		}
	case err != nil:
		log.Fatalf("Clone: create workspace metadata %s: %v", wsLogDir, err)
	}

	if fi, err := os.Lstat(canonicalDest); err != nil {
		if fresh {
			_ = os.RemoveAll(wsLogDir)
		}
		log.Fatalf("Clone: Failed to access dest_dir %q: %v", destDir, err)
	} else if !fi.IsDir() {
		if fresh {
			_ = os.RemoveAll(wsLogDir)
		}
		log.Fatalf("Clone: dest_dir %q is not a directory", destDir)
	}

	upperDir := filepath.Join(wsLogDir, "upper")
	if fresh {
		if err := os.Mkdir(upperDir, 0755); err != nil {
			_ = os.RemoveAll(wsLogDir)
			log.Fatalf("Clone: Failed to create upper directory %s: %v", upperDir, err)
		}
	} else if fi, err := os.Lstat(upperDir); err != nil || !fi.IsDir() {
		log.Fatalf("Clone: recovery requires the existing upper directory %s; metadata was preserved", upperDir)
	}

	exePath, err := os.Executable()
	if err != nil {
		if fresh {
			_ = os.RemoveAll(wsLogDir)
		}
		log.Fatalf("Clone: Failed to get executable path: %v", err)
	}
	sisoFsBin := filepath.Join(filepath.Dir(exePath), "sitc-vfs")

	// Generate a fresh, exact mount tag so a mount placed here by anything
	// else (an unrelated filesystem, a concurrent clone) can never be
	// mistaken for ours.
	mountTag, err := randomMountTag()
	if err != nil {
		if fresh {
			_ = os.RemoveAll(wsLogDir)
		}
		log.Fatalf("Clone: Failed to generate mount tag: %v", err)
	}

	// Compile FUSE daemon arguments
	fsArgs := []string{
		"--cas_root=" + filepath.Join(home, ".cache", "siso", "cas"),
		"--upper_dir=" + upperDir,
		"--direct_mount_strict=false",
		"--mount_tag=" + mountTag,
		"--log_level=" + *logLevel,
		"--startup_gate_fd=3",
	}
	if absLocalDir != "" {
		fsArgs = append(fsArgs, "--local_lower_dir="+absLocalDir)
	}
	if rootDigest != "" {
		fsArgs = append(fsArgs, "--root_digest="+rootDigest)
	}
	// Always forwarded, so the CLI and daemon defaults cannot drift silently.
	fsArgs = append(fsArgs, fmt.Sprintf("--prefetch_tree=%v", *prefetchTree))
	fsArgs = append(fsArgs, fmt.Sprintf("--prefetch_max_file_size=%d", *prefetchMaxFileSize))
	fsArgs = append(fsArgs, fmt.Sprintf("--cas_max_bytes=%d", *casMaxBytes))

	fsArgs = append(fsArgs, reapiDaemonFlags(reapiOpt)...)
	fsArgs = append(fsArgs, "--credential_helper="+credentialHelper)
	if *pprofAddr != "" {
		fsArgs = append(fsArgs, "--pprof_addr="+*pprofAddr)
	}
	// The default lives in the workspace, so sitc delete removes it and a
	// dev machine collects no stray logs. A caller that wants the log to
	// outlive the workspace, including the daemon's shutdown lines, points
	// it somewhere else.
	daemonLog := *logFile
	if daemonLog == "" {
		daemonLog = filepath.Join(wsLogDir, "sitc-vfs.log")
	} else if daemonLog, err = filepath.Abs(daemonLog); err != nil {
		log.Fatalf("Clone: Failed to resolve absolute path of --log_file: %v", err)
	}
	fsArgs = append(fsArgs, "--log_file="+daemonLog)
	fsArgs = append(fsArgs, canonicalDest)

	log.Printf("Clone: Spawning sitc-vfs daemon natively on host mountpoint: %s...", canonicalDest)

	rec := &ownerRecord{
		Version:       ownerRecordVersion,
		LexicalDest:   destDir,
		CanonicalDest: canonicalDest,
		Tag:           mountTag,
	}
	if err := writeOwnerRecord(wsLogDir, rec); err != nil {
		if fresh {
			_ = os.RemoveAll(wsLogDir)
		}
		log.Fatalf("Clone: Failed to write workspace owner file: %v", err)
	}

	fuseLogFile, err := os.OpenFile(filepath.Join(wsLogDir, "sitc-vfs.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		if fresh {
			_ = os.RemoveAll(wsLogDir)
		}
		log.Fatalf("Clone: Failed to create FUSE log: %v", err)
	}
	gateRead, gateWrite, err := os.Pipe()
	if err != nil {
		_ = fuseLogFile.Close()
		if fresh {
			_ = os.RemoveAll(wsLogDir)
		}
		log.Fatalf("Clone: Failed to create startup gate: %v", err)
	}

	fuseCmd := exec.Command(sisoFsBin, fsArgs...)
	fuseCmd.Stdout = fuseLogFile
	fuseCmd.Stderr = fuseLogFile
	fuseCmd.ExtraFiles = []*os.File{gateRead}
	fuseCmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	if err := fuseCmd.Start(); err != nil {
		_ = gateRead.Close()
		_ = gateWrite.Close()
		_ = fuseLogFile.Close()
		if fresh {
			_ = os.RemoveAll(wsLogDir)
		}
		log.Fatalf("Clone: Failed to start sitc-vfs daemon: %v", err)
	}
	_ = gateRead.Close()
	_ = fuseLogFile.Close()
	exited := make(chan error, 1)
	go func() { exited <- fuseCmd.Wait() }()
	if err := publishDaemonIdentityAndRelease(wsLogDir, rec, fuseCmd.Process.Pid, gateWrite); err != nil {
		_ = syscall.Kill(-fuseCmd.Process.Pid, syscall.SIGKILL)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			log.Fatalf("Clone: %v; daemon did not exit and metadata was preserved at %s", err, wsLogDir)
		}
		if cleanupErr := cleanupFailedClone(wsLogDir, rec, fresh, defaultLifecycleOps()); cleanupErr != nil {
			log.Fatalf("Clone: %v; cleanup also failed and metadata was preserved: %v", err, cleanupErr)
		}
		log.Fatalf("Clone: startup identity publication failed: %v", err)
	}

	log.Println("Clone: Waiting for FUSE mount to become ready...")
	endpointStr, err := waitForReadiness(canonicalDest, mountTag, exited, 15*time.Second, 100*time.Millisecond, defaultLifecycleOps())
	if err != nil {
		if cleanupErr := cleanupFailedClone(wsLogDir, rec, fresh, defaultLifecycleOps()); cleanupErr != nil {
			log.Fatalf("Clone: %v; cleanup also failed and metadata was preserved: %v", err, cleanupErr)
		}
		log.Fatalf("Clone: %v. Check logs at: %s/sitc-vfs.log", err, wsLogDir)
	}

	log.Printf("Clone: FUSE union workspace cloned successfully at: %s", destDir)
	log.Printf("Clone: sitc-vfs gRPC endpoint is active at %s", endpointStr)
}

func runDeleteSubcommand() {
	deleteCmd := flag.NewFlagSet("delete", flag.ExitOnError)
	err := deleteCmd.Parse(os.Args[2:])
	if err != nil {
		log.Fatalf("Delete: Failed to parse flags: %v", err)
	}

	args := deleteCmd.Args()
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "Usage: sitc delete <dest_dir>\n")
		os.Exit(1)
	}

	destDir, err := filepath.Abs(args[0])
	if err != nil {
		log.Fatalf("Delete: Failed to resolve absolute path of dest_dir: %v", err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Delete: Failed to get home dir: %v", err)
	}
	wsLogDir := workspace.Dir(home, destDir)

	rec, err := readOwnerRecord(wsLogDir)
	if err != nil {
		log.Fatalf("Delete: no valid V2 owner metadata at %s; refusing to unmount or signal anything. Manual cleanup is required: %v", wsLogDir, err)
	}
	canonicalDest, err := canonicalize(destDir)
	if err != nil {
		log.Fatalf("Delete: %v", err)
	}
	if err := validateOwnerRecord(rec, destDir, canonicalDest); err != nil {
		log.Fatalf("Delete: owner metadata does not match the requested destination; manual cleanup is required: %v", err)
	}
	lock, err := acquireWorkspaceLock(home, canonicalDest)
	if err != nil {
		log.Fatalf("Delete: %v", err)
	}
	defer lock.Close()

	rec2, err := readOwnerRecord(wsLogDir)
	if err != nil {
		log.Fatalf("Delete: owner file changed under lock: %v", err)
	}
	if err := validateOwnerRecord(rec2, destDir, canonicalDest); err != nil || *rec2 != *rec {
		log.Fatalf("Delete: owner file for %s changed under lock; retry sitc delete.", destDir)
	}
	if err := quiesceWorkspace(rec, defaultLifecycleOps()); err != nil {
		log.Fatalf("Delete: teardown failed; metadata was preserved for retry: %v", err)
	}
	if err := os.RemoveAll(wsLogDir); err != nil {
		log.Fatalf("Delete: remove workspace metadata: %v", err)
	}
	log.Printf("Delete: Workspace %s unmounted and cleaned up successfully.", filepath.Base(wsLogDir))
}

// ownerMountAccepted reports whether a mount may be unmounted for an
// owner-file workspace: it must be a FUSE mount carrying our exact tag.
func ownerMountAccepted(fstype, source, tag string) bool {
	return fstype == "fuse.sitc-vfs" && source == tag
}

// mountInfo returns the filesystem type and source of the mount at
// mountpoint, or mounted=false when nothing is mounted there. With stacked
// mounts the topmost entry wins. A non-nil error means the mount table could
// not be read; callers must treat that as "unknown", never as "not mounted".
func mountInfo(mountpoint string) (fstype, source string, mounted bool, err error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", "", false, err
	}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		// The mountpoint is field 5; the "-" separator is followed by
		// the filesystem type and the source.
		sep := slices.Index(fields, "-")
		if sep < 5 || sep+2 >= len(fields) {
			continue
		}
		if unescapeMountPath(fields[4]) != mountpoint {
			continue
		}
		fstype = fields[sep+1]
		source = fields[sep+2]
		mounted = true
	}
	return fstype, source, mounted, nil
}

// canonicalize resolves path for mount-table comparison without touching the
// mountpoint itself: it canonicalizes the parent (which must exist) and
// re-appends the final component. A wedged FUSE mount at path therefore never
// hangs the resolution. It does not Lstat path; callers require a real
// directory only once they know nothing is mounted there.
func canonicalize(path string) (string, error) {
	parent, base := filepath.Dir(path), filepath.Base(path)
	realParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", fmt.Errorf("cannot resolve parent of %q: %w", path, err)
	}
	return filepath.Join(realParent, base), nil
}

// workspaceLockPath is the per-destination lock file, keyed by the canonical
// destination. It lives outside the removable workspace metadata dir so
// deleting that dir never drops a held lock.
func workspaceLockPath(home, canonicalDest string) string {
	sum := sha256.Sum256([]byte(canonicalDest))
	return filepath.Join(home, ".siso", "workspace", "locks", hex.EncodeToString(sum[:])[:16]+".lock")
}

// acquireWorkspaceLock takes the per-destination lock (non-blocking). Closing
// the returned file releases it. On contention it fails so a second clone or
// delete of the same destination cannot run concurrently.
func acquireWorkspaceLock(home, canonicalDest string) (*os.File, error) {
	lockPath := workspaceLockPath(home, canonicalDest)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(int(f.Fd()))
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("workspace operation already in progress for %s", canonicalDest)
	}
	return f, nil
}

// ownerRecordVersion is the schema version of the workspace owner file. A
// mismatch fails closed rather than guessing an older layout.
const ownerRecordVersion = 2

// ownerRecord is the workspace ownership file sitc clone writes before
// starting the daemon and sitc delete verifies before unmounting. The tag
// binds the record to the exact FUSE mount source; the daemon identity
// (filled in after start) lets delete stop the right process.
type ownerRecord struct {
	Version       int    `json:"version"`
	LexicalDest   string `json:"lexical_dest"`
	CanonicalDest string `json:"canonical_dest"`
	Tag           string `json:"tag"`
	PID           int    `json:"pid"`
	StartTime     uint64 `json:"start_time"`
	BootID        string `json:"boot_id"`
}

func ownerFilePath(wsLogDir string) string {
	return filepath.Join(wsLogDir, "owner.json")
}

// writeOwnerRecord writes rec atomically (temp + rename) into wsLogDir.
func writeOwnerRecord(wsLogDir string, rec *ownerRecord) error {
	if err := os.MkdirAll(wsLogDir, 0755); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(wsLogDir, ".owner_")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, ownerFilePath(wsLogDir)); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// readOwnerRecord reads and validates a V2 owner file. Missing, old and
// malformed metadata is never accepted for mount or process operations.
func readOwnerRecord(wsLogDir string) (*ownerRecord, error) {
	data, err := os.ReadFile(ownerFilePath(wsLogDir))
	if err != nil {
		return nil, err // includes os.ErrNotExist for legacy mode
	}
	var rec ownerRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("malformed owner file in %s: %w", wsLogDir, err)
	}
	if err := validateOwnerRecord(&rec, "", ""); err != nil {
		return nil, fmt.Errorf("invalid owner file in %s: %w", wsLogDir, err)
	}
	return &rec, nil
}

// randomMountTag returns a fresh, unguessable FUSE mount source tag. Keeping
// the sitc-vfs prefix keeps the mount recognizable in mountinfo while the
// random suffix makes the tag exact: no other mount can share it.
func randomMountTag() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "sitc-vfs-" + hex.EncodeToString(b[:]), nil
}

// unescapeMountPath decodes the octal escapes (\040 and so on) that
// mountinfo uses for special characters in paths.
func unescapeMountPath(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// currentBootID returns the kernel's boot ID, or "" if unavailable.
func currentBootID() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// processStartTime returns the start time of pid: field 22 of
// /proc/<pid>/stat, in clock ticks since boot. Together with the PID it
// identifies a process until reboot.
func processStartTime(pid int) (uint64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	// The comm field can contain spaces and parentheses; fields count
	// from after the last ')'.
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return 0, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	fields := strings.Fields(string(data[i+1:]))
	// fields[0] is field 3 (state), so starttime (field 22) is fields[19].
	if len(fields) < 20 {
		return 0, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	return strconv.ParseUint(fields[19], 10, 64)
}
