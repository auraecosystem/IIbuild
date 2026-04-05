// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"

	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/execute/localexec"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/toolsupport/fusesandbox"
	"go.chromium.org/build/siso/toolsupport/nsjailutil"
)

// fuseSandboxManager manages the long-lived FUSE mount shared across
// all actions during a build session.
type fuseSandboxManager struct {
	root       *fusesandbox.PassthroughRoot
	server     *fuse.Server
	mountpoint string
	scratchDir string
}

func newFuseSandboxManager(workspaceRoot, workDir string) (*fuseSandboxManager, error) {
	mountpoint, err := os.MkdirTemp(workDir, "fuse-mount.*")
	if err != nil {
		return nil, fmt.Errorf("create FUSE mountpoint: %w", err)
	}
	scratchDir, err := os.MkdirTemp(workDir, "fuse-scratch.*")
	if err != nil {
		return nil, fmt.Errorf("create FUSE scratch dir: %w", err)
	}
	root, server, err := fusesandbox.MountPassthroughFS(mountpoint, workspaceRoot)
	if err != nil {
		os.RemoveAll(mountpoint)
		os.RemoveAll(scratchDir)
		return nil, err
	}
	return &fuseSandboxManager{
		root:       root,
		server:     server,
		mountpoint: mountpoint,
		scratchDir: scratchDir,
	}, nil
}

func (m *fuseSandboxManager) Close() error {
	err := m.server.Unmount()
	os.RemoveAll(m.mountpoint)
	os.RemoveAll(m.scratchDir)
	return err
}

// fuseSandboxExecutor wraps an executor to add FUSE-based file access
// tracking and dependency validation via nsjail + overlayfs.
type fuseSandboxExecutor struct {
	b      *Builder
	config map[string]string

	// Per-action state, set during Run().
	sandboxID    string
	recorder     *fusesandbox.AccessRecorder
	overlay      *fusesandbox.OverlayDirs
	overlayBase  string
	writtenFiles []string
	jail         *nsjailutil.NSJail
}

func newFuseSandboxExecutor(_ context.Context, b *Builder, config map[string]string) (*fuseSandboxExecutor, error) {
	exePath := config["nsjail_path"]
	if exePath == "" {
		return nil, errors.New("nsjail_path is not specified for fuse sandbox")
	}
	workDir := config["fuse_workdir"]
	if workDir == "" {
		return nil, errors.New("fuse_workdir is not specified for fuse sandbox")
	}
	if !filepath.IsAbs(workDir) {
		workDir = filepath.Join(b.path.WorkspaceRoot, workDir)
	}
	if err := os.MkdirAll(workDir, 0755); err != nil {
		return nil, fmt.Errorf("create fuse_workdir: %w", err)
	}

	// Lazily initialize the shared FUSE mount.
	b.fuseSandboxOnce.Do(func() {
		mgr, err := newFuseSandboxManager(b.path.WorkspaceRoot, workDir)
		if err != nil {
			b.fuseSandboxErr = err
			return
		}
		b.fuseSandboxMgr = mgr
	})
	if b.fuseSandboxErr != nil {
		return nil, fmt.Errorf("init FUSE sandbox: %w", b.fuseSandboxErr)
	}

	return &fuseSandboxExecutor{
		b:      b,
		config: config,
	}, nil
}

func (f *fuseSandboxExecutor) Run(ctx context.Context, cmd *execute.Cmd) error {
	mgr := f.b.fuseSandboxMgr

	// Generate a unique sandbox ID.
	f.sandboxID = fmt.Sprintf("fuse-%s-%d", cmd.ID, time.Now().UnixNano())
	f.recorder = fusesandbox.NewAccessRecorder()

	// Register the sandbox with the FUSE PassthroughRoot.
	fusePath, err := mgr.root.RegisterSandbox(f.sandboxID, f.recorder, mgr.mountpoint)
	if err != nil {
		return fmt.Errorf("register FUSE sandbox: %w", err)
	}
	defer mgr.root.UnregisterSandbox(f.sandboxID)

	// Create overlayfs directories. Cleanup is deferred to Close()
	// because logLocalExec() needs to read overlay state after Run().
	overlayBase, err := os.MkdirTemp(mgr.scratchDir, "overlay.*")
	if err != nil {
		return fmt.Errorf("create overlay dir: %w", err)
	}
	f.overlayBase = overlayBase

	outDir := f.b.path.BaseDir
	fuseOutDir := filepath.Join(fusePath, outDir)
	f.overlay, err = fusesandbox.NewOverlayDirs(overlayBase, fuseOutDir)
	if err != nil {
		return fmt.Errorf("create overlay dirs: %w", err)
	}

	// Pre-create output parent directories in the overlay upper
	// layer so that the action can write to them. Without this,
	// actions that create files (e.g. touch_file.py) would fail
	// because the parent directory doesn't exist in either the
	// overlay upper or the FUSE lower on a fresh build.
	for _, output := range cmd.AllOutputs() {
		rel, relErr := filepath.Rel(outDir, output)
		if relErr != nil || !filepath.IsLocal(rel) {
			continue
		}
		dir := filepath.Dir(filepath.Join(f.overlay.Upper, rel))
		if mkErr := os.MkdirAll(dir, 0755); mkErr != nil {
			return fmt.Errorf("create output dir in overlay: %w", mkErr)
		}
	}

	// Build nsjail request.
	nsjailWorkDir := f.config["fuse_workdir"]
	if !filepath.IsAbs(nsjailWorkDir) {
		nsjailWorkDir = filepath.Join(f.b.path.WorkspaceRoot, nsjailWorkDir)
	}
	req := nsjailutil.Request{
		ExePath:         f.config["nsjail_path"],
		JailRootDir:     nsjailWorkDir,
		WorkspaceRoot:   f.b.path.WorkspaceRoot,
		WorkDir:         f.b.path.BaseDir,
		ExecRoot:        f.b.path.WorkspaceRoot,
		SrcDir:          fusePath,
		SkipInputMounts: true,
		OverlayMounts: []nsjailutil.OverlayMount{
			{
				LowerDir: fuseOutDir,
				UpperDir: f.overlay.Upper,
				WorkDir:  f.overlay.Work,
				Target:   filepath.Join(f.b.path.WorkspaceRoot, outDir),
			},
		},
	}

	fsys := f.b.hashFS.FileSystem(ctx, "/")
	jail, err := nsjailutil.New(ctx, fsys, req)
	if err != nil {
		return fmt.Errorf("create nsjail: %w", err)
	}
	// Store immediately so Close() can clean up the jail dir
	// even if execution fails (e.g. context canceled by racing).
	f.jail = jail

	cmd.StdoutWriter()
	cmd.StderrWriter()
	newCmd := &execute.Cmd{}
	*newCmd = *cmd
	// nsjail uses execve() which doesn't search PATH, so resolve
	// bare command names (like "python3") to absolute paths.
	resolvedArgs := make([]string, len(cmd.Args))
	copy(resolvedArgs, cmd.Args)
	resolvedArgs[0] = resolveExecutable(resolvedArgs[0])
	newCmd.Args, err = jail.Args(ctx, resolvedArgs...)
	if err != nil {
		return fmt.Errorf("setup nsjail args: %w", err)
	}
	// FUSE sandbox captures outputs via overlay — no need to
	// copy from jail dir.
	newCmd.ExecRootInJailDir = ""

	clog.Infof(ctx, "fuse-sandbox run %q", newCmd.Args)
	// Use Exec (not Run) so that localexec doesn't try to record
	// outputs — they're in the overlay, not the workspace yet.
	// We record once after copying below.
	err = localexec.Exec(ctx, newCmd)
	cmd.SetActionResult(newCmd.ActionResult())
	if err != nil {
		return fmt.Errorf("nsjail in %s: %w", jail.Dir(), err)
	}

	// Copy declared outputs from overlay upper to the real workspace.
	// Undeclared outputs are left in the overlay (discarded on cleanup)
	// and reported as violations in logLocalExec.
	// Use copyFile instead of os.Rename because the overlay may
	// be on a different filesystem (cross-device link).
	f.writtenFiles, err = f.overlay.WrittenFiles()
	if err != nil {
		return fmt.Errorf("enumerate overlay writes: %w", err)
	}
	declaredOutputs := make(map[string]struct{}, len(cmd.AllOutputs()))
	for _, o := range cmd.AllOutputs() {
		declaredOutputs[o] = struct{}{}
	}
	for _, rel := range f.writtenFiles {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fullPath := outDir + "/" + rel
		if _, ok := declaredOutputs[fullPath]; !ok {
			continue
		}
		src := filepath.Join(f.overlay.Upper, rel)
		dst := filepath.Join(f.b.path.WorkspaceRoot, outDir, rel)
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0755); mkErr != nil {
			return fmt.Errorf("create output dir: %w", mkErr)
		}
		if cpErr := copyFile(src, dst); cpErr != nil {
			return fmt.Errorf("copy output %s: %w", rel, cpErr)
		}
	}

	// Record outputs now that they've been copied to the workspace.
	if recErr := cmd.RecordOutputsFromLocal(ctx, time.Now()); recErr != nil {
		clog.Warningf(ctx, "fuse-sandbox record outputs: %v", recErr)
	}

	return nil
}

// copyFile copies src to dst, preserving file mode. It tries
// os.Rename first and falls back to a byte copy for cross-device.
func copyFile(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil {
		return nil
	}
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	sf, err := os.Open(src)
	if err != nil {
		return err
	}
	defer sf.Close()
	fi, err := sf.Stat()
	if err != nil {
		return err
	}
	df, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode())
	if err != nil {
		return err
	}
	if _, err := io.Copy(df, sf); err != nil {
		df.Close()
		return err
	}
	return df.Close()
}

// resolveExecutable resolves a bare command name (no path separators)
// to an absolute path by searching directories that are bind-mounted
// into the nsjail. nsjail uses execve() which doesn't search PATH, so
// we must resolve it ourselves (same approach as kajiya's
// executor.go:312-321). Only directories from the default PublicDirs
// are searched, since those are the only ones available inside the jail.
func resolveExecutable(name string) string {
	if strings.Contains(name, "/") {
		return name
	}
	// Must match the default PublicDirs in nsjailutil.New().
	for _, dir := range []string{
		"/usr/bin", "/bin",
		"/usr/lib", "/usr/lib64",
	} {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return name
}

// appendRustInputs adds .rmeta files from the output directory as
// declared inputs for Rust actions. rustc may read .rmeta files from
// other toolchain output directories for cross-toolchain type
// resolution (e.g. compiler_builtins in the default toolchain reading
// .rmeta from clang_x64_for_rust_host_build_tools). These files are
// not reachable via ninja graph edge walking and must be allowed
// explicitly.
func appendRustInputs(inputs []string, actionName, outDir string, observedReads []string) []string {
	if !strings.Contains(actionName, "rust") {
		return inputs
	}
	outPrefix := outDir + "/"
	for _, path := range observedReads {
		if strings.HasSuffix(path, ".rmeta") && strings.HasPrefix(path, outPrefix) {
			inputs = append(inputs, path)
		}
	}
	return inputs
}

func (f *fuseSandboxExecutor) Close() error {
	if f.overlayBase != "" {
		os.RemoveAll(f.overlayBase)
	}
	if f.jail == nil {
		return nil
	}
	return f.jail.Close()
}

func (f *fuseSandboxExecutor) logLocalExec(ctx context.Context, step *Step, dur time.Duration) error {
	command := step.def.Binding("command")
	if len(command) > 256 {
		command = command[:256] + " ..."
	}
	// Merge both the build graph inputs and the Siso-augmented
	// cmd.Inputs for validation. step.def.Inputs() has the ninja
	// build graph inputs (including resolved phony targets like
	// sysroot and compiler binaries from GN tool inputs).
	// step.cmd.Inputs has additional inputs added by Siso's
	// starlark config (e.g. toolchain filegroups for bindgen and
	// rust steps). Using the union ensures both sources of truth
	// are considered.
	allInputs := step.def.Inputs(ctx)
	allInputs = append(allInputs, step.cmd.Inputs...)
	allInputs = append(allInputs, step.cmd.ToolInputs...)

	// Include the response file (.rsp) if present. Ninja writes
	// response files before running the command (for long command
	// lines), but they aren't listed as explicit deps.
	if step.cmd.RSPFile != "" {
		allInputs = append(allInputs, step.cmd.RSPFile)
	}

	allOutputs := step.cmd.AllOutputs()
	var output string
	if len(allOutputs) > 0 {
		output = allOutputs[0]
	}

	// Collect observed reads. Written files were stashed during Run()
	// because the overlay may be cleaned up before this is called.
	observedReads := f.recorder.ObservedPaths()
	writtenFiles := f.writtenFiles

	// For Rust actions, rustc may read .rmeta files from other
	// toolchain output directories (cross-toolchain type
	// resolution). These files are not reachable via the ninja
	// graph walk and must be allowed explicitly. We check observed
	// reads for .rmeta files in the output directory.
	allInputs = appendRustInputs(allInputs, step.cmd.ActionName, f.b.path.BaseDir, observedReads)

	// Run validation.
	ignorePattern := step.def.Binding("ignore_extra_input_pattern")
	result := fusesandbox.Validate(
		observedReads,
		allInputs,
		writtenFiles,
		allOutputs,
		f.b.path.BaseDir,
		ignorePattern,
	)

	purity := "true"
	if result.HasViolations() {
		purity = "false"
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, `cmd: %s pure:%t/fuse-%s restat:%t %s
action: %s %s
command: %q %d
observed_reads: %d
written_files: %d
undeclared_inputs: %d
undeclared_outputs: %d
unused_inputs: %d
`,
		step, step.cmd.Pure, purity, step.cmd.Restat, dur,
		step.cmd.ActionName, output,
		command, dur.Milliseconds(),
		len(observedReads),
		len(writtenFiles),
		len(result.UndeclaredInputs),
		len(result.UndeclaredOutputs),
		len(result.UnusedInputs))

	if result.HasViolations() || result.HasWarnings() {
		buf.WriteString(result.Error())
	}
	buf.WriteString("\n")

	if _, err := f.b.localexecLogWriter.Write(buf.Bytes()); err != nil {
		clog.Warningf(ctx, "failed to log fuse sandbox exec: %v", err)
	}

	if result.HasWarnings() {
		clog.Warningf(ctx, "fuse-sandbox %s: %s", step, result.Error())
	}
	if result.HasViolations() {
		clog.Warningf(ctx, "fuse-sandbox %s: %s", step, result.Error())
		if step.cmd.Pure {
			if experiments.Enabled("keep-going-impure", "fuse-sandbox impure cmd %s %s %s", step, step.cmd.ActionName, command) {
				return nil
			}
			return fmt.Errorf("fuse-sandbox: %s", result.Error())
		}
	}
	return nil
}
