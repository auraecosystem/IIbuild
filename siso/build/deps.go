// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	log "github.com/golang/glog"

	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/path"
	"go.chromium.org/build/siso/toolsupport/gccutil"
	"go.chromium.org/build/siso/toolsupport/makeutil"
	"go.chromium.org/build/siso/toolsupport/msvcutil"
)

type depsProcessor interface {
	// create new cmd for fast deps run
	DepsFastCmd(context.Context, *Builder, *execute.Cmd) (*execute.Cmd, error)

	// fix step.cmd and returns deps inputs.
	// paths are workspace relative.
	DepsCmd(context.Context, *Builder, *Step) (path.Set, error)

	// collects deps after cmd run.
	// paths are relative to the out dir.
	DepsAfterRun(context.Context, *Builder, *Step) ([]string, error)
}

var depsProcessors = map[string]depsProcessor{
	"depfile": depsDepfile{},
	"gcc":     depsGCC{},
	"msvc":    depsMSVC{},
}

// depsExpandInputs expands step.cmd.Inputs.
// result will not contain labels nor non-existing files.
func depsExpandInputs(ctx context.Context, b *Builder, step *Step) {
	ctx, span := trace.NewSpan(ctx, "deps-expand-inputs")
	defer span.Close(nil)

	fsys := b.hashFS.FileSystem(ctx, filepath.Join(step.cmd.WorkspaceRoot, string(step.cmd.WorkDir)))

	// deps=gcc,msvc with sources doesn't need to expand inputs.
	switch step.cmd.Deps {
	case "gcc":
		params, err := gccutil.ExtractScanDepsParams(ctx, step.cmd.Args, step.cmd.Env, fsys)
		if err == nil && len(params.Sources) > 0 {
			return
		}
	case "msvc":
		params, err := msvcutil.ExtractScanDepsParams(ctx, step.cmd.Args, step.cmd.Env, fsys)
		if err == nil && len(params.Sources) > 0 {
			return
		}
	}

	expanded := step.def.ExpandedInputs(ctx)
	// seen records every path we've looked at, including ones
	// rejected by the label filter or a failed stat; that way a
	// duplicate in step.cmd.Inputs or expanded does not cause a
	// second stat syscall on a path we already rejected. inputs
	// collects survivors as a plain slice; uniqueness is the
	// invariant of the seen.Add gate above each append, so the
	// slice is wrapped zero-copy with SetFromUniqueSlice.
	seen := path.AcquireSetBuilder()
	defer path.ReleaseSetBuilder(seen)
	inputs := make([]path.Path, 0, step.cmd.Inputs.Len()+expanded.Len())
	for in := range step.cmd.Inputs.All() {
		if !seen.Add(in) {
			continue
		}
		// labels are expanded in expanded,
		// so no need to preserve it in inputs.
		ins := string(in)
		if strings.Contains(ins, ":") {
			if runtime.GOOS == "windows" && filepath.IsAbs(ins) {
				if strings.Contains(ins[2:], ":") {
					continue
				}
			} else {
				continue
			}
		}
		if _, err := b.hashFS.Stat(ctx, b.path.WorkspaceRoot, in); err != nil {
			clog.Warningf(ctx, "deps stat error %s: %v", in, err)
			continue
		}
		inputs = append(inputs, in)
	}
	for in := range expanded.All() {
		if !seen.Add(in) {
			continue
		}
		if _, err := b.hashFS.Stat(ctx, b.path.WorkspaceRoot, in); err != nil {
			clog.Warningf(ctx, "deps stat error %s: %v", in, err)
			continue
		}
		inputs = append(inputs, in)
	}
	clog.Infof(ctx, "deps expands %d -> %d", step.cmd.Inputs.Len(), len(inputs))
	step.cmd.Inputs = path.SetFromUniqueSlice(inputs)
}

// depsFixCmd checks the purity of the command by checking step inputs and deps.
func depsFixCmd(ctx context.Context, b *Builder, step *Step, deps path.Set) {
	err := checkDepsExist(ctx, b, step.def.ExpandedCaseSensitives(ctx, deps))
	if err != nil {
		clog.Warningf(ctx, "check deps exist: %v", err)
		step.cmd.Pure = false
		return
	}
	step.cmd.Pure = true
}

func depsCmd(ctx context.Context, b *Builder, step *Step) error {
	started := time.Now()
	defer func() {
		step.metrics.DepsScanTime = IntervalMetric(time.Since(started))
	}()

	ds, found := depsProcessors[step.cmd.Deps]
	if found {
		start := time.Now()
		baseInputs := step.def.DepsBaseInputs(ctx, step.cmd.ToolInputs)
		depsIns, err := ds.DepsCmd(ctx, b, step)
		depsInPaths := step.def.ExpandedCaseSensitives(ctx, depsIns)
		ps := path.AcquireSetBuilder()
		ps.Merge(baseInputs)
		ps.Merge(depsInPaths)
		inputs := ps.Build()
		path.ReleaseSetBuilder(ps)
		clog.Infof(ctx, "%s-deps %d %s: %v", step.cmd.Deps, inputs.Len(), time.Since(start), err)
		if err != nil {
			return err
		}
		if log.V(2) {
			clog.Infof(ctx, "inputs: %q", inputs)
		}
		step.cmd.Inputs = inputs
		// DepsCmd should set Pure=true or false.
	}
	return nil
}

func depsAfterRun(ctx context.Context, b *Builder, step *Step) ([]string, error) {
	ds, found := depsProcessors[step.cmd.Deps]
	if !found {
		if log.V(1) {
			clog.Infof(ctx, "update deps; unexpected deps=%q", step.cmd.Deps)
		}
		// deps= is not set, but depfile= is set.
		if step.cmd.Depfile != "" {
			err := checkDepfile(ctx, b, step)
			if err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	deps, err := ds.DepsAfterRun(ctx, b, step)
	if err != nil {
		return nil, err
	}
	return deps, nil
}

func checkDepsExist(ctx context.Context, b *Builder, depsIns path.Set) error {
	ctx, span := trace.NewSpan(ctx, "check-deps-exist")
	defer span.Close(nil)

	span.SetAttr("deps-inputs", depsIns.Len())
	entries, err := b.hashFS.Entries(ctx, b.path.WorkspaceRoot, depsIns)
	if err != nil {
		return fmt.Errorf("failed to get entries: %w", err)
	}
	if len(entries) < depsIns.Len() {
		// if deps inputs disappeared, it would be problematic to use the depsIns.
		// don't use .siso_deps, but fallback to scandeps to collect actual include files.
		return fmt.Errorf("missing files in deps %d: %w", depsIns.Len()-len(entries), fs.ErrNotExist)
	}

	return nil
}

func checkDepfile(ctx context.Context, b *Builder, step *Step) error {
	// need to write depfile on disk even if output_local_strategy skips downloading. b/355099718
	err := b.hashFS.Flush(ctx, b.path.WorkspaceRoot, path.SetOf(step.cmd.Depfile))
	if err != nil {
		return fmt.Errorf("failed to fetch depfile %q: %w", step.cmd.Depfile, err)
	}
	fsys := b.hashFS.FileSystem(ctx, b.path.WorkspaceRoot)
	deps, err := makeutil.ParseDepsFile(ctx, fsys, string(step.cmd.Depfile))
	if err != nil {
		return fmt.Errorf("failed to parse depfile %q: %w", step.cmd.Depfile, err)
	}
	err = checkDeps(ctx, b, step, deps)
	if err != nil {
		return fmt.Errorf("error in depfile %q: %w", step.cmd.Depfile, err)
	}
	return nil
}

func checkDeps(ctx context.Context, b *Builder, step *Step, deps []string) error {
	// TODO: implement check that deps output (target in depfile "<target>: <dependencyList>") matches build graph's output.

	if step.cmd.Outputs.IsEmpty() {
		return fmt.Errorf("check deps: no cmd outputs")
	}
	var checkInputs []path.Path

	platform := step.cmd.Platform
	if step.useReclient() && step.cmd.REProxyConfig != nil {
		// TODO: get platform for use_remote_exec_wrapper case.
		platform = step.cmd.REProxyConfig.Platform
	}
	relocatableReq := platform["InputRootAbsolutePath"] == ""
	for _, dep := range deps {
		// remote relocatableReq should not have absolute path dep.
		if filepath.IsAbs(dep) {
			if relocatableReq {
				clog.Warningf(ctx, "check deps: abs path in deps %s: platform=%v", dep, platform)
				if platform != nil {
					return fmt.Errorf("absolute path in deps %q of %q: use input_root_absolute_path=true for %q (siso config: %s): %w", dep, step, step.cmd.Outputs.At(0), step.def.RuleName(), errNotRelocatable)
				}
			}
			continue
		}
		// all dep (== inputs) should exist just after step ran.
		input := path.New(b.path.MaybeFromRelative(ctx, dep))
		fi, err := b.hashFS.Stat(ctx, b.path.WorkspaceRoot, input)
		if errors.Is(err, fs.ErrNotExist) {
			// file may be read by handler and not found
			// and generated after that (e.g. gn_logs.txt)
			// forget and check again.
			b.hashFS.Forget(ctx, b.path.WorkspaceRoot, path.SetOf(input))
			fi, err = b.hashFS.Stat(ctx, b.path.WorkspaceRoot, input)
		}
		if err != nil {
			return fmt.Errorf("deps input %q not exist: %w", dep, err)
		}
		// input should not be output.
		if step.cmd.Outputs.Contains(input) {
			return fmt.Errorf("deps input %q is output", dep)
		}
		if len(fi.CmdHash()) == 0 {
			// source, not generated file
			// ok to be in deps even if it is not in step's input.
			continue
		}
		if dep == "build.ninja" {
			// build.ninja should have been updated at the beginning of the build.
			continue
		}
		checkInputs = append(checkInputs, input)
	}
	if experiments.Enabled("check-deps", "") || experiments.Enabled("fail-on-bad-deps", "") {
		// deps slice may carry duplicates from the depfile parser;
		// wrap once at the contract boundary.
		unknownBadDep, err := step.def.CheckInputDeps(ctx, path.SetFromSlice(checkInputs))
		if err != nil {
			clog.Warningf(ctx, "deps error: %v", err)
			if unknownBadDep && experiments.Enabled("fail-on-bad-deps", "") {
				return fmt.Errorf("deps error: %w", err)
			}
			stderr := step.cmd.Stderr()
			w := step.cmd.StderrWriter()
			if len(stderr) != 0 && !bytes.HasSuffix(stderr, []byte("\n")) {
				fmt.Fprintf(w, "\n")
			}
			fmt.Fprintf(w, "deps error: %v\n", err)
		}
	}
	return nil
}
