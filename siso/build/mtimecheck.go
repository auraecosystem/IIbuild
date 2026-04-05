// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"time"

	log "github.com/golang/glog"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/reapi/digest"
)

type targetState struct {
	dirtyErr error
	mtime    time.Time
	changed  bool
}

// needToRun checks whether step needs to run or not.
func (b *Builder) needToRun(ctx context.Context, stepDef StepDef, stepManifest *stepManifest) bool {
	if stepDef.IsPhony() {
		var dirtyErr error
		_, mtime, err := inputMtime(ctx, b, stepDef)

		if errors.Is(err, errDirty) {
			// if phony's inputs are dirty, mark this phony's output as dirty.
			dirtyErr = err
		}
		for _, outpath := range stepManifest.outputs {
			b.targets.Store(outpath, targetState{
				dirtyErr: dirtyErr,
				mtime:    mtime,
			})
			if dirtyErr != nil || log.V(1) {
				clog.Infof(ctx, "phony output %s dirty=%v mtime=%v", outpath, dirtyErr, mtime)
			}
		}
		// nothing to run for phony target.
		return false
	}
	return !b.checkUpToDate(ctx, stepDef, stepManifest)
}

// checkUpToDate returns true if outputs are already up-to-date and
// no need to run command.
func (b *Builder) checkUpToDate(ctx context.Context, stepDef StepDef, stepManifest *stepManifest) bool {
	ctx, span := trace.NewSpan(ctx, "mtime-check")
	defer span.Close(nil)

	generator := stepDef.Binding("generator") != ""

	out0, outmtime, cmdhash, edgehash := outputMtime(ctx, b, stepManifest.outputs, stepDef.Binding("restat") != "")
	lastIn, inmtime, err := inputMtime(ctx, b, stepDef)

	// TODO(b/288419130): make sure it covers all cases as ninja does.

	outname := b.path.MaybeToWD(ctx, out0)
	lastInName := b.path.MaybeToWD(ctx, lastIn)

	// Hash-invalidation can only skip a rebuild when the step's
	// command and edge (input/output list) are unchanged. If either
	// changed, the step must run regardless of input content.
	hashInvalidationOK := experiments.Enabled("hash-invalidation", "") &&
		(generator || bytes.Equal(cmdhash, stepManifest.cmdHash)) &&
		bytes.Equal(edgehash, stepManifest.edgeHash)

	if err != nil {
		clog.Infof(ctx, "need %v", err)
		reason := "missing-inputs"
		switch {
		case errors.Is(err, ErrMissingDeps):
			reason = "missing-deps"
		case errors.Is(err, ErrStaleDeps):
			reason = "stale-deps"
		case errors.Is(err, errDirty):
			reason = "dirty"
			// hash-invalidation: if dirty only because of mtime
			// change (IsChanged from intra-session write), check
			// if content actually changed. Only when output exists
			// (first build must always run).
			if !outmtime.IsZero() && hashInvalidationOK && b.stepDigestCheck(ctx, stepDef) {
				clog.Infof(ctx, "hash-invalidation: all inputs content unchanged, skip rebuild")
				span.SetAttr("run-reason", "hash-clean")
				fmt.Fprintf(b.explainWriter, "hash-invalidation: %s inputs content unchanged\n", outname)
				return true
			}
		}
		span.SetAttr("run-reason", reason)
		fmt.Fprintf(b.explainWriter, "deps for %s %s: %v\n", outname, reason, err)
		return false
	}
	if outmtime.IsZero() {
		clog.Infof(ctx, "need: output doesn't exist")
		span.SetAttr("run-reason", "no-output")
		fmt.Fprintf(b.explainWriter, "output %s doesn't exist\n", outname)
		return false
	}
	if inmtime.After(outmtime) {
		// hash-invalidation: mtime changed but content may be the same.
		if hashInvalidationOK && b.stepDigestCheck(ctx, stepDef) {
			clog.Infof(ctx, "hash-invalidation: all inputs content unchanged despite mtime, skip rebuild")
			span.SetAttr("run-reason", "hash-clean")
			fmt.Fprintf(b.explainWriter, "hash-invalidation: %s inputs content unchanged\n", outname)
			return true
		}
		clog.Infof(ctx, "need: in:%s > out:%s %s: in:%s out:%s", lastIn, out0, inmtime.Sub(outmtime), inmtime, outmtime)
		span.SetAttr("run-reason", "dirty")
		fmt.Fprintf(b.explainWriter, "output %s older than most recent input %s: out:%s in:+%s\n", outname, lastInName, outmtime.Format(time.RFC3339), inmtime.Sub(outmtime))
		return false
	}
	if !generator && !bytes.Equal(cmdhash, stepManifest.cmdHash) {
		clog.Infof(ctx, "need: cmdhash differ %q -> %q", base64.StdEncoding.EncodeToString(cmdhash), base64.StdEncoding.EncodeToString(stepManifest.cmdHash))
		span.SetAttr("run-reason", "cmdhash-update")
		if len(cmdhash) == 0 {
			fmt.Fprintf(b.explainWriter, "command line not found in log for %s\n", outname)
		} else {
			fmt.Fprintf(b.explainWriter, "command line changed for %s\n", outname)
		}
		return false
	}
	if len(edgehash) == 0 {
		// old version of siso didn't record edgehash...
		// TODO: remove this condition?
		clog.Warningf(ctx, "missing edgehash in output")
	} else if !bytes.Equal(edgehash, stepManifest.edgeHash) {
		reasonLog := fmt.Sprintf("edgehash differ %q -> %q", base64.StdEncoding.EncodeToString(edgehash), base64.StdEncoding.EncodeToString(stepManifest.edgeHash))
		reasonExplain := "edge changed"
		if sandbox := stepDef.Sandbox(); len(sandbox) > 0 {
			// we might just toggle sandboxing on?
			edgehashNoSandbox := calculateEdgeHash(stepManifest.inputs, stepManifest.outputs, nil)
			if bytes.Equal(edgehash, edgehashNoSandbox) {
				reasonLog = "toggle sandbox on: " + reasonLog
				reasonExplain = "toggle sandbox on"
			}
		} else {
			// we might just toggle sandboxing off?
			edgehashWithSandbox := calculateEdgeHash(stepManifest.inputs, stepManifest.outputs, []string{"sandbox"})
			if bytes.Equal(edgehash, edgehashWithSandbox) {
				reasonLog = "toggle sandbox off: " + reasonLog
				reasonExplain = "toggle sandbox off"
			}
		}
		clog.Infof(ctx, "need: %s", reasonLog)
		fmt.Fprintf(b.explainWriter, "%s for %s\n", reasonExplain, outname)
		return false
	}
	if b.clobber {
		clog.Infof(ctx, "need: clobber")
		span.SetAttr("run-reason", "clobber")
		// explain once at the beginning of the build.
		return false
	}
	if b.outputLocal != nil {
		numOuts := len(stepManifest.outputs)
		depFile := stepDef.Depfile(ctx)
		if depFile != "" {
			numOuts++
		}
		localOutputs := make([]string, 0, numOuts)
		seen := make(map[string]bool)
		for _, outPath := range stepManifest.outputs {
			if seen[outPath] {
				continue
			}
			seen[outPath] = true
			if !b.outputLocal(ctx, outPath) {
				continue
			}
			localOutputs = append(localOutputs, outPath)
		}
		if depFile != "" {
			switch stepDef.Binding("deps") {
			case "gcc", "msvc":
			default:
				if b.outputLocal(ctx, depFile) {
					localOutputs = append(localOutputs, depFile)
				}
			}
		}
		if len(localOutputs) > 0 {
			err := b.hashFS.Flush(ctx, b.path.ExecRoot, localOutputs)
			if err != nil {
				clog.Infof(ctx, "need: no local outputs %q: %v", localOutputs, err)
				span.SetAttr("run-reason", "missing-local-outputs")
				fmt.Fprintf(b.explainWriter, "output %s flush error %s: %v", outname, localOutputs, err)
				return false
			}
			if log.V(1) {
				clog.Infof(ctx, "flush all outputs %s", localOutputs)
			}
		}
	}

	if log.V(1) {
		clog.Infof(ctx, "skip: in:%s < out:%s %s", lastIn, out0, outmtime.Sub(inmtime))
	}
	span.SetAttr("skip", true)
	return true
}

// outputMtime returns the oldest modified output, its timestamp and
// command hash / edge hash that produced the outputs of the step.
func outputMtime(ctx context.Context, b *Builder, outputs []string, restat bool) (string, time.Time, []byte, []byte) {
	var oerr error
	var outmtime time.Time
	var outcmdhash []byte
	var edgehash []byte
	out0 := ""
	for i, outPath := range outputs {
		statPath := DirTargetPath(outPath)
		fi, err := b.hashFS.Stat(ctx, b.path.ExecRoot, statPath)
		if err != nil {
			if oerr == nil {
				out0 = outPath
				oerr = err
			}
			continue
		}
		if log.V(1) {
			clog.Infof(ctx, "out-cmdhash %d:%s %s", i, outPath, base64.StdEncoding.EncodeToString(fi.CmdHash()))
		}
		if i == 0 {
			outcmdhash = fi.CmdHash()
			edgehash = fi.EdgeHash()
		}
		if !bytes.Equal(outcmdhash, fi.CmdHash()) {
			if log.V(1) {
				clog.Infof(ctx, "out-cmdhash differ %s %s->%s", outPath, base64.StdEncoding.EncodeToString(outcmdhash), base64.StdEncoding.EncodeToString(fi.CmdHash()))
			}
			outcmdhash = nil
		}
		var t time.Time
		if restat {
			t = fi.UpdatedTime()
		} else {
			t = fi.ModTime()
		}
		if IsDirTarget(outPath) {
			effectiveMtime, walkErr := dirEffectiveMtime(b.hashFS.FileSystem(ctx, b.path.ExecRoot), statPath)
			if walkErr != nil {
				clog.Warningf(ctx, "walk dir output %s: %v", outPath, walkErr)
			} else if effectiveMtime.After(t) {
				t = effectiveMtime
			}
		}
		if outmtime.IsZero() {
			outmtime = t
			out0 = outPath
			continue
		}
		if outmtime.After(t) {
			outmtime = t
			out0 = outPath
		}
	}
	if oerr != nil {
		outmtime = time.Time{}
	}
	return out0, outmtime, outcmdhash, edgehash
}

var errDirty = errors.New("dirty")

// inputMtime returns the last modified input and its modified timestamp.
// it will return errDirty if input file has been updated in the build session.
func inputMtime(ctx context.Context, b *Builder, stepDef StepDef) (string, time.Time, error) {
	var inmtime time.Time
	lastIn := ""
	ins := stepDef.TriggerInputs(ctx)
	depsIter, err := stepDef.DepInputs(ctx)
	if err != nil {
		return "", inmtime, fmt.Errorf("failed to load deps: %w", err)
	}
	var retErr error
	appendSeq(ins, depsIter)(func(in string) bool {
		var mtime time.Time
		var changed bool
		isDir := IsDirTarget(in)
		lookupPath := DirTargetPath(in)
		v, ok := b.targets.Load(in)
		if ok {
			// seen/phony target
			ts, ok := v.(targetState)
			if !ok {
				retErr = fmt.Errorf("unexpected value in b.targets for %s: %T", in, v)
				return false
			}
			if ts.dirtyErr != nil {
				retErr = fmt.Errorf("input %s: %w", in, ts.dirtyErr)
				return false
			}
			mtime = ts.mtime
			changed = ts.changed
		} else {
			fsys := b.hashFS.FileSystem(ctx, b.path.ExecRoot)
			fi, err := fsys.Stat(lookupPath)
			if log.V(1) {
				clog.Infof(ctx, "input %q -> %v", in, err)
			}
			for _, fi := range fsys.Visited(fi) {
				if mtime.Before(fi.ModTime()) {
					mtime = fi.ModTime()
				}
				if !changed {
					changed = fi.IsChanged()
				}
				if len(fi.CmdHash()) > 0 {
					// generated file.
					// android platform uses dangling
					// symlink for output, so ignore
					// Stat error.
					err = nil
					if fi.Mode()&fs.ModeSymlink == 0 {
						break
					}
					// For symlinks, continue to check
					// the target file's mtime/content.
				}
			}
			if err != nil {
				b.targets.Store(in, targetState{
					dirtyErr: err,
				})
				retErr = fmt.Errorf("input %s: %w", in, err)
				return false
			}
			if isDir {
				effectiveMtime, walkErr := dirEffectiveMtime(fsys, lookupPath)
				if walkErr != nil {
					clog.Warningf(ctx, "walk dir input %s: %v", in, walkErr)
				} else if effectiveMtime.After(mtime) {
					mtime = effectiveMtime
				}
			}
			b.targets.Store(in, targetState{
				mtime:   mtime,
				changed: changed,
			})
		}
		if inmtime.Before(mtime) {
			inmtime = mtime
			lastIn = in
		}
		if changed {
			retErr = fmt.Errorf("input %s: %w", in, errDirty)
			return false
		}
		return true
	})
	if retErr != nil {
		return "", inmtime, retErr
	}
	return lastIn, inmtime, nil
}

// stepDigestCheck compares current input digests against the recorded
// digests from the previous build. Returns true if all inputs match
// (content unchanged despite mtime change). Returns false if any input
// genuinely changed or if no previous record exists.
//
// TODO: Once hash-invalidation is rolled out and stable, consider
// replacing per-input digest storage with a single combined fingerprint
// (hash of all input digests). This would reduce state file size and
// make comparison O(1) instead of O(N). We currently keep individual
// digests to aid debugging during rollout.
func (b *Builder) stepDigestCheck(ctx context.Context, stepDef StepDef) bool {
	outputs := stepDef.Outputs(ctx)
	if len(outputs) == 0 {
		return false
	}
	// Get the recorded input digests from the output's hashfs entry.
	fi, err := b.hashFS.Stat(ctx, b.path.ExecRoot, outputs[0])
	if err != nil {
		return false
	}
	recordedPaths, recordedDigests := fi.InputDigests()
	if recordedPaths == nil {
		// No previous record (first build).
		return false
	}

	// Build a map of recorded digests by path.
	recorded := make(map[string]digest.Digest, len(recordedPaths))
	for i, p := range recordedPaths {
		recorded[p] = recordedDigests[i]
	}

	// Check both trigger inputs and dep inputs against recorded.
	// Also count checked inputs to detect removed inputs.
	// Use seen map to deduplicate — TriggerInputs and DepInputs
	// may overlap, and double-counting would break the removed
	// input detection (checked > len(recorded) → false rebuild).
	checked := 0
	seen := make(map[string]bool)
	checkInput := func(in string) bool {
		lookupPath := DirTargetPath(in)
		if seen[lookupPath] {
			return true
		}
		seen[lookupPath] = true
		prev, ok := recorded[lookupPath]
		if !ok {
			// Input not in previous record (new input added).
			return false
		}
		if prev.IsZero() {
			return false
		}
		// Try cached digest first (reliable after Phase 1
		// reconciliation). For directories, e.d is always zero
		// so we fall back to computing from disk.
		inputFI, err := b.hashFS.Stat(ctx, b.path.ExecRoot, lookupPath)
		if err != nil {
			return false
		}
		current := inputFI.Digest()
		if current.IsZero() {
			current, err = b.hashFS.DigestFromDisk(ctx, b.path.ExecRoot, lookupPath)
			if err != nil || current.IsZero() {
				return false
			}
		}
		checked++
		return current == prev
	}

	for _, in := range stepDef.TriggerInputs(ctx) {
		if !checkInput(in) {
			return false
		}
	}
	depsIter, err := stepDef.DepInputs(ctx)
	if err == nil {
		allClean := true
		depsIter(func(in string) bool {
			if !checkInput(in) {
				allClean = false
				return false
			}
			return true
		})
		if !allClean {
			return false
		}
	}
	// Defense-in-depth: if inputs were removed since last recording,
	// the recorded set has more entries than we checked. Force rebuild.
	// In practice, the edgehash guard in checkUpToDate prevents
	// stepDigestCheck from being called when inputs change (edgehash
	// covers both generator and non-generator rules).
	if checked != len(recorded) {
		return false
	}
	return true
}

// dirEffectiveMtime walks a directory recursively and returns the maximum
// modification time across all files and subdirectories.
func dirEffectiveMtime(fsys fs.FS, dir string) (time.Time, error) {
	var maxMtime time.Time
	err := fs.WalkDir(fsys, dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(maxMtime) {
			maxMtime = info.ModTime()
		}
		return nil
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("walk dir %s: %w", dir, err)
	}
	return maxMtime, nil
}

func appendSeq(ins []string, iter func(func(string) bool)) func(yield func(string) bool) {
	// ins should be unique inputs.
	// iter (deps log) should also be unique inputs,
	// but input in iter may be duplicated with input in ins.
	seen := make(map[string]bool, len(ins))
	return func(yield func(string) bool) {
		for _, in := range ins {
			seen[in] = true
			if !yield(in) {
				return
			}
		}
		iter(func(in string) bool {
			if seen[in] {
				return true
			}
			return yield(in)
		})
	}
}
