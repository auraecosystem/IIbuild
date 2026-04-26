// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"
	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

// Executor is a local executor that executes actions on the local machine.
// It uses a ContentAddressableStorage to fetch all required inputs for the action
// into a sandbox directory, executes the action in that sandbox directory, and
// then uploads the output files and directories to the CAS after the action has finished.
type Executor struct {
	cas             *blobstore.ContentAddressableStorage
	images          *ImageRepository
	nsjailPath      string
	sandboxBase     string
	sandboxStrategy SandboxStrategy
	trees           *TreeRepository
	allowHostFS     bool
	traceInputs     bool

	// defaultTimeout is the timeout applied when the Action does not
	// specify Action.timeout itself. Must be positive.
	defaultTimeout time.Duration

	// workerName identifies this worker on the ExecutedActionMetadata.worker
	// field. Defaults to the host's hostname; falls back to "kajiya" if the
	// hostname can't be resolved or is empty.
	workerName string

	// FuseFS-specific fields. Only set when sandboxStrategy == FuseFS.
	fuseRoot       *CASRoot
	fuseServer     *fuse.Server
	fuseMountpoint string
}

// New creates a new Executor.
// baseDir is a directory used to store temporary files required during execution, such as
// sandbox directories.
// cas is the ContentAddressableStorage to use for fetching and uploading blobs.
// defaultTimeout is the per-action wall-clock timeout applied when the Action
// itself does not specify Action.timeout. Must be positive.
func New(baseDir string, cas *blobstore.ContentAddressableStorage, sb SandboxStrategy, allowHostFS bool, traceInputs bool, defaultTimeout time.Duration) (*Executor, error) {
	if baseDir == "" {
		return nil, fmt.Errorf("baseDir must be set")
	}

	if cas == nil {
		return nil, fmt.Errorf("cas must be set")
	}

	if defaultTimeout <= 0 {
		return nil, fmt.Errorf("defaultTimeout must be positive, got %s", defaultTimeout)
	}

	// Create the data directory if it doesn't exist.
	err := os.Mkdir(baseDir, 0755)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("failed to create directory %q: %w", baseDir, err)
	}

	// Create the image repository.
	images, err := NewImageRepository(filepath.Join(baseDir, "images"))
	if err != nil {
		return nil, fmt.Errorf("failed to create image repository: %w", err)
	}

	// Remove any existing sandboxes that might have been left over from a previous run.
	sandboxBase := filepath.Join(baseDir, "tmp")
	if dirs, err := os.ReadDir(sandboxBase); err == nil || errors.Is(err, fs.ErrNotExist) {
		for _, d := range dirs {
			deleteSandbox(filepath.Join(sandboxBase, d.Name()))
		}
		if len(dirs) > 0 {
			slog.Info("removed leftover sandboxes", "count", len(dirs))
		}
	} else {
		return nil, fmt.Errorf("failed to read sandbox base directory: %w", err)
	}

	// Create the base directory for sandboxes.
	if err := os.Mkdir(sandboxBase, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("failed to create sandbox base %q: %w", sandboxBase, err)
	}

	// Create the tree repository. It's only used for nested overlay filesystems.
	var trees *TreeRepository
	treeRoot := filepath.Join(baseDir, "trees")
	if sb == NestedOverlayFS {
		trees, err = newTreeRepository(treeRoot, cas)
		if err != nil {
			return nil, fmt.Errorf("failed to create tree repository: %w", err)
		}
	} else {
		if err := os.RemoveAll(treeRoot); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("failed to remove tree repository: %w", err)
		}
	}

	// Mount the CAS-backed FUSE filesystem. It's only used for the FuseFS strategy.
	var fuseRoot *CASRoot
	var fuseServer *fuse.Server
	fuseMountpoint := filepath.Join(baseDir, "fuse")
	if sb == FuseFS {
		if err := os.Mkdir(fuseMountpoint, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("failed to create FUSE mountpoint: %w", err)
		}
		// Try to unmount a stale FUSE mount from a previous run that may have
		// crashed without cleaning up.
		_ = exec.Command("fusermount3", "-u", fuseMountpoint).Run()
		fuseRoot, fuseServer, err = MountCASFS(fuseMountpoint)
		if err != nil {
			return nil, fmt.Errorf("failed to mount CAS FUSE filesystem: %w", err)
		}
		slog.Info("CAS FUSE filesystem mounted", "mountpoint", fuseMountpoint)
	} else {
		// Try to unmount and clean up the FUSE mountpoint if it exists.
		_ = exec.Command("fusermount3", "-u", fuseMountpoint).Run()
		if err := os.Remove(fuseMountpoint); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("failed to remove FUSE mountpoint", "error", err)
		}
	}

	// Try to find nsjail in the PATH.
	nsjailPath := ""
	if runtime.GOOS == "linux" {
		nsjailPath, err = exec.LookPath("nsjail")
		if err != nil {
			return nil, fmt.Errorf("🚨 required tool 'nsjail' not found in PATH")
		}
	}

	if traceInputs && sb != FuseFS {
		slog.Warn("--trace_inputs is only supported with the FuseFS sandbox strategy; ignoring")
		traceInputs = false
	}

	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = "kajiya"
	}

	return &Executor{
		cas:             cas,
		images:          images,
		nsjailPath:      nsjailPath,
		sandboxBase:     sandboxBase,
		sandboxStrategy: sb,
		traceInputs:     traceInputs,
		trees:           trees,
		allowHostFS:     allowHostFS,
		defaultTimeout:  defaultTimeout,
		workerName:      hostname,
		fuseRoot:        fuseRoot,
		fuseServer:      fuseServer,
		fuseMountpoint:  fuseMountpoint,
	}, nil
}

// Close cleans up resources held by the Executor. Must be called on shutdown.
func (e *Executor) Close() error {
	if e.fuseServer != nil {
		e.fuseRoot.Close()
		if err := e.fuseServer.Unmount(); err != nil {
			return fmt.Errorf("failed to unmount CAS FUSE filesystem: %w", err)
		}
		slog.Info("CAS FUSE filesystem unmounted")
	}
	return nil
}

// Execute executes the given action and returns the result. The opts
// parameter carries per-call inputs from the surrounding execution service
// — currently the queued_timestamp used to populate ExecutedActionMetadata.
// SkipCacheLookup is a no-op here: local execution doesn't consult any
// remote cache, and the surrounding execution.Service has already bypassed
// the local action cache before calling us when the request asked for it.
func (e *Executor) Execute(action *model.Action, opts model.ExecuteOptions) (*repb.ActionResult, error) {
	// Capture phase boundaries for ExecutedActionMetadata. Each
	// timestamppb.Now() corresponds to one of the standard REAPI timing
	// fields; the metadata is attached to the result before returning,
	// including in the TimeoutError partial-result path.
	md := &repb.ExecutedActionMetadata{
		Worker:               e.workerName,
		WorkerStartTimestamp: timestamppb.Now(),
	}
	if !opts.QueuedTimestamp.IsZero() {
		md.QueuedTimestamp = timestamppb.New(opts.QueuedTimestamp)
	}

	// Build a sandbox directory for the action.
	sandboxDir, err := os.MkdirTemp(e.sandboxBase, "*")
	if err != nil {
		return nil, fmt.Errorf("failed to create sandbox directory: %w", err)
	}
	defer func() {
		// Deregister the FUSE sandbox before deleting the sandbox directory,
		// so the kernel doesn't try to access inodes that are being removed.
		if e.sandboxStrategy == FuseFS {
			e.fuseRoot.UnregisterSandbox(filepath.Base(sandboxDir))
		}
		deleteSandbox(sandboxDir)
	}()

	var recorder *AccessRecorder
	if e.traceInputs {
		recorder = NewAccessRecorder()
	}

	sb := &Sandbox{
		cas:            e.cas,
		trees:          e.trees,
		sandboxDir:     sandboxDir,
		strategy:       e.sandboxStrategy,
		fuseRoot:       e.fuseRoot,
		fuseMountpoint: e.fuseMountpoint,
		recorder:       recorder,
	}

	// Stage the input files and directories into the sandbox.
	md.InputFetchStartTimestamp = timestamppb.Now()
	if err := sb.Prepare(action); err != nil {
		return nil, fmt.Errorf("failed to prepare input root: %w", err)
	}
	md.InputFetchCompletedTimestamp = timestamppb.Now()

	// Execute the command.
	md.ExecutionStartTimestamp = timestamppb.Now()
	actionResult, err := e.executeCommand(sb, action)
	md.ExecutionCompletedTimestamp = timestamppb.Now()
	if err != nil {
		// On timeout, promote whatever stdout/stderr the process emitted
		// into the CAS so the partial result is usable, then surface the
		// TimeoutError to the caller. Outputs are intentionally not
		// uploaded because the action did not run to completion.
		var toErr *model.TimeoutError
		if errors.As(err, &toErr) {
			md.OutputUploadStartTimestamp = timestamppb.Now()
			if serr := e.saveStdOutErr(toErr.Result, opts.InlineStdout, opts.InlineStderr); serr != nil {
				return nil, serr
			}
			md.OutputUploadCompletedTimestamp = timestamppb.Now()
			md.WorkerCompletedTimestamp = timestamppb.Now()
			attachExecutionMetadata(toErr.Result, md)
			return nil, toErr
		}
		return nil, fmt.Errorf("failed to execute command: %w", err)
	}

	// Save stdout and stderr to the CAS and update their digests in the action result.
	md.OutputUploadStartTimestamp = timestamppb.Now()
	if err := e.saveStdOutErr(actionResult, opts.InlineStdout, opts.InlineStderr); err != nil {
		return nil, err
	}

	// Go through all output files and directories and upload them to the CAS.
	if err := sb.UploadOutputs(action, actionResult); err != nil {
		return nil, fmt.Errorf("failed to upload outputs: %w", err)
	}

	// Honour the client's inline_output_files hints, reading the just-uploaded
	// content back out of the CAS for each requested path.
	if err := e.inlineOutputFileContents(actionResult, opts.InlineOutputFiles); err != nil {
		return nil, fmt.Errorf("failed to inline output contents: %w", err)
	}
	md.OutputUploadCompletedTimestamp = timestamppb.Now()

	// Attach observed input paths to the action result as auxiliary metadata.
	if recorder != nil {
		if err := attachObservedInputs(actionResult, recorder); err != nil {
			return nil, fmt.Errorf("failed to attach observed inputs: %w", err)
		}
	}

	md.WorkerCompletedTimestamp = timestamppb.Now()
	attachExecutionMetadata(actionResult, md)
	return actionResult, nil
}

// attachExecutionMetadata installs md on ar, preserving any AuxiliaryMetadata
// that earlier steps (e.g. attachObservedInputs) may have written.
func attachExecutionMetadata(ar *repb.ActionResult, md *repb.ExecutedActionMetadata) {
	if ar.ExecutionMetadata != nil {
		md.AuxiliaryMetadata = ar.ExecutionMetadata.AuxiliaryMetadata
	}
	ar.ExecutionMetadata = md
}

// maxInlineSize caps the per-stream / per-output-file content the executor
// will inline in an ExecuteResponse. Sized to leave room for the rest of
// the response within the 4 MiB gRPC default. Anything larger is dropped
// from the inline channel; the digest is still set so the client can fetch
// the content separately.
const maxInlineSize = 1 * 1024 * 1024

// saveStdOutErr saves stdout and stderr to the CAS and updates their digests
// on the action result. When the caller asked for stdout/stderr to be
// inlined and the content fits within maxInlineSize, the corresponding
// *Raw field stays populated; otherwise it is cleared so the client falls
// back to fetching by digest.
func (e *Executor) saveStdOutErr(actionResult *repb.ActionResult, inlineStdout, inlineStderr bool) error {
	d, err := e.cas.Put(actionResult.StdoutRaw)
	if err != nil {
		return status.Errorf(codes.Internal, "failed to put stdout into CAS: %v", err)
	}
	actionResult.StdoutDigest = d.ToProto()

	d, err = e.cas.Put(actionResult.StderrRaw)
	if err != nil {
		return status.Errorf(codes.Internal, "failed to put stderr into CAS: %v", err)
	}
	actionResult.StderrDigest = d.ToProto()

	if !inlineStdout || len(actionResult.StdoutRaw) > maxInlineSize {
		actionResult.StdoutRaw = nil
	}
	if !inlineStderr || len(actionResult.StderrRaw) > maxInlineSize {
		actionResult.StderrRaw = nil
	}

	return nil
}

// inlineOutputFileContents populates OutputFile.Contents on every output
// whose path is in want, reading the bytes back from the CAS. Files larger
// than maxInlineSize are skipped; the digest alone is left for the client
// to fetch by reference.
func (e *Executor) inlineOutputFileContents(ar *repb.ActionResult, want map[string]struct{}) error {
	if len(want) == 0 {
		return nil
	}
	for _, of := range ar.OutputFiles {
		if _, ok := want[of.Path]; !ok {
			continue
		}
		if of.Digest == nil || of.Digest.SizeBytes > maxInlineSize {
			continue
		}
		d, err := digest.NewFromProto(of.Digest)
		if err != nil {
			return fmt.Errorf("invalid output digest for %q: %w", of.Path, err)
		}
		data, err := e.cas.Get(d)
		if err != nil {
			return fmt.Errorf("read inline contents for %q: %w", of.Path, err)
		}
		of.Contents = data
	}
	return nil
}

// buildNsjailArgs builds the arguments for nsjail.
func (e *Executor) buildNsjailArgs(sb *Sandbox, imageDir string, action *model.Action) []string {
	// REAPI paths are relative to the input root, so by default the
	// action is fully relocatable and we mount its inputs at "/mnt".
	// Clients whose tooling bakes absolute paths into outputs (e.g.
	// __FILE__ in C/C++ debug info) can override this via the
	// "InputRootAbsolutePath" Platform property; the model parses and
	// validates that property, and the sandbox mounts the inputs at the
	// requested path.
	inputRoot := action.EffectiveInputRootAbsolutePath()

	workDir := filepath.Join(inputRoot, action.WorkingDir)
	searchPath := []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

	// If we're not using a container image, it means the action should be executed
	// on the host, so we need to set the image path to "/". Otherwise, nsjail will
	// run the command in a completely empty root filesystem, which will fail.
	if imageDir == "" {
		imageDir = "/"
	}

	args := []string{
		e.nsjailPath,
		"--quiet",
		"--chroot", imageDir,
		"--cwd", workDir,
		"--env", "HOME=" + workDir,
		"--env", "PATH=" + strings.Join(searchPath, ":"),
	}

	// Add any extra args required by the sandbox.
	args = append(args, sb.extraNsjailArgs...)

	// We don't need to set the values of the environment variables here because we
	// already set them in the environment of the nsjail process.
	for _, v := range action.EnvVars {
		args = append(args, "--env", v.Name)
	}

	// Provide a minimal /dev environment. We need to explicitly set the mode to 0755,
	// because otherwise nsjail sets the sticky bit on /dev, which causes "Permission denied"
	// errors when shells try to write into /dev/null.
	// See: https://github.com/lucidBrot/kctf-usage?tab=readme-ov-file#mount-devnull
	args = append(args, "--mount", "none:/dev:tmpfs:mode=0755")
	args = append(args, "--bindmount", "/dev/null")
	args = append(args, "--bindmount_ro", "/dev/zero")

	// Python and other tools use /dev/shm for shared memory, so we need to mount it.
	// Otherwise we get errors like this:
	// _multiprocessing.SemLock(kind, value, maxvalue)
	//   OSError: [Errno 38] Function not implemented
	args = append(args, "--tmpfsmount", "/dev/shm")

	// Some tools use /tmp for temporary files, so we need to mount it.
	// Otherwise we get errors like this:
	//   clang: error: unable to make temporary file: Read-only file system
	args = append(args, "--mount", "none:/tmp:tmpfs:size=2G")

	// nsjail applies rather strict resource limits by default, which can cause
	// some tools to fail. We disable them here for now, until we figure out
	// a set of limits that works for most tools.
	args = append(args, "--disable_rlimits")

	// nsjail doesn't look up argv[0] in PATH, so we need to resolve it ourselves
	// and pass it to nsjail via --exec_file.
	if !strings.ContainsAny(action.Args[0], "/") {
		for _, p := range searchPath {
			if _, err := os.Stat(filepath.Join(imageDir, p, action.Args[0])); err == nil {
				args = append(args, "--exec_file", filepath.Join(p, action.Args[0]))
				break
			}
		}
	}

	return append(args, "--")
}

// executeCommand runs cmd in the sandboxDir, which must already have been prepared by the caller.
// If we were able to execute the command, a valid ActionResult will be returned and error is nil.
// This includes the case where we ran the command, and it exited with an exit code != 0.
// If the command was killed for exceeding its effective timeout (Action.timeout, or the
// executor's defaultTimeout when Action.timeout is zero), executeCommand returns a
// *model.TimeoutError carrying whatever stdout/stderr was captured before the kill.
// However, if something went wrong during preparation or while spawning the process, an error is returned.
func (e *Executor) executeCommand(sb *Sandbox, action *model.Action) (*repb.ActionResult, error) {
	var args []string

	if e.nsjailPath != "" {
		// Prepare the container image for the action, if one is specified.
		var imageDir string
		if action.ContainerImage != "" {
			var err error
			imageDir, err = e.images.FetchImage(action.ContainerImage)
			if err != nil {
				return nil, fmt.Errorf("failed to fetch container image: %w", err)
			}
		} else if !e.allowHostFS {
			return nil, fmt.Errorf("action has no container image and --allow_host_fs is not set; refusing to expose host filesystem")
		}

		// If nsjail is available, we use it to sandbox the command.
		args = e.buildNsjailArgs(sb, imageDir, action)
	} else {
		// Otherwise, we just run the command directly on the host.
		// However, we can only do this if the action doesn't require a container image.
		if action.ContainerImage != "" {
			return nil, fmt.Errorf("action requires container image, but nsjail is not available")
		}
	}

	args = append(args, action.Args...)

	// Effective timeout: the Action's own timeout if set, else the server default.
	// Action.Timeout was already validated in model.LoadAction; >0 means the
	// client requested a specific deadline.
	effectiveTimeout := action.Timeout
	if effectiveTimeout <= 0 {
		effectiveTimeout = e.defaultTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), effectiveTimeout)
	defer cancel()

	c := exec.CommandContext(ctx, args[0], args[1:]...)

	// If we're using nsjail, the working directory doesn't really matter, because nsjail will
	// change to the correct working directory inside the sandbox anyway. However, if we're not
	// using nsjail, we need to set the working directory to the sandbox directory.
	c.Dir = sb.sandboxDir
	if e.nsjailPath == "" {
		c.Dir = filepath.Join(c.Dir, action.WorkingDir)
	}

	for _, v := range action.EnvVars {
		c.Env = append(c.Env, fmt.Sprintf("%s=%s", v.Name, v.Value))
	}

	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr

	runErr := c.Run()
	// If the context's deadline fired, exec.CommandContext SIGKILLs the
	// process; c.Run then returns a non-ExitError. Surface that as a
	// TimeoutError with the partial output so the caller can return a
	// REAPI ExecuteResponse with DEADLINE_EXCEEDED.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, &model.TimeoutError{
			Result: &repb.ActionResult{
				ExitCode:  int32(c.ProcessState.ExitCode()),
				StdoutRaw: stdout.Bytes(),
				StderrRaw: stderr.Bytes(),
			},
			Timeout: effectiveTimeout,
		}
	}
	if runErr != nil {
		// ExitError just means that the command returned a non-zero exit code.
		// In that case we just set the ExitCode in the ActionResult to it.
		// However, other errors mean that something went wrong, and we need to
		// return them to the caller.
		if exitErr := (&exec.ExitError{}); !errors.As(runErr, &exitErr) {
			return nil, runErr
		}
	}

	return &repb.ActionResult{
		ExitCode:  int32(c.ProcessState.ExitCode()),
		StdoutRaw: stdout.Bytes(),
		StderrRaw: stderr.Bytes(),
	}, nil
}

func deleteSandbox(dir string) {
	// The "work" directory is a special case, because it is used by the kernel as a temporary
	// scratch space for overlayfs. It will usually be empty or only contain very few
	// directories or marker files without any permission bits set. We need to reset them so
	// that os.RemoveAll() below can successfully delete this dir.
	_ = filepath.WalkDir(filepath.Join(dir, "work"), func(path string, d fs.DirEntry, err error) error {
		if d.IsDir() {
			_ = os.Chmod(path, 0700)
		}
		return nil
	})

	// First, try to delete the sandbox via os.RemoveAll. This works in most cases and is the
	// fastest way, using the least amount of CPU and syscalls.
	if err := os.RemoveAll(dir); err == nil {
		return
	}

	// If that didn't work, the action probably created a directory with restrictive
	// permissions, so we need to walk through all directories and make them writable.
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if d.IsDir() {
			fi, err := d.Info()
			if err != nil {
				slog.Error("failed to get file info", "path", path, "error", err)
				return nil
			}
			mode := fi.Mode()
			if mode&0200 == 0 {
				err = os.Chmod(path, mode|0200)
				if err != nil {
					slog.Error("failed to chmod", "path", path, "error", err)
				}
			}
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		slog.Error("failed to remove sandbox", "path", dir, "error", err)
	}
}
