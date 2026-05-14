// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	log "github.com/golang/glog"

	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

type actionCacheMap interface {
	Add(context.Context, digest.Digest, digest.Digest) error
	List(context.Context, digest.Digest) iter.Seq2[*rpb.Action, error]
}

type tapFactory interface {
	New(context.Context, *Builder, execute.Executor) (execute.Executor, error)
}

func (b *Builder) runTwoPhaseCaching(ctx context.Context, step *Step) error {
	ctx, span := trace.NewSpan(ctx, "run-twophasecaching")
	defer span.Close(nil)
	dedupInputs(ctx, step.cmd)
	// disable canonicalize dir to match input root with local
	// TODO: canonicalize dir in matchInputRoot.
	step.cmd.CanonicalizeDir = false

	if step.cmd.RSPFile != "" {
		// TODO: rsp file may be disappeared in matchAction??
		err := b.hashFS.Flush(ctx, b.path.WorkspaceRoot, []string{step.cmd.RSPFile})
		clog.Infof(ctx, "flush %q: %v", step.cmd.RSPFile, err)
	}

	phase := stepCacheCheck
	step.setPhase(phase)
	lookupKey, err := b.computePartialActionDigest(ctx, step)
	if err != nil {
		clog.Warningf(ctx, "failed to compute lookup key: %v", err)
		return b.execLocal(ctx, step)
	}
	step.metrics.TwoPhaseCachingKey = lookupKey.String()
	err = b.checkTwoPhaseCaching(ctx, step, lookupKey)
	if err == nil {
		return nil
	}
	clog.Infof(ctx, "two phase cache: %v", err)
	// no match
	err = b.execLocal(ctx, step)
	if err != nil {
		return err
	}
	err = b.addActionInCache(ctx, lookupKey, step)
	if err != nil {
		return err
	}
	return nil
}

func (b *Builder) computePartialActionDigest(ctx context.Context, step *Step) (digest.Digest, error) {
	pcmd := step.cmd.Clone()
	pcmd.Inputs = step.def.TriggerInputs(ctx)
	pcmd.Pure = true // not pure, but to make calculate digest.
	return pcmd.Digest(ctx, nil)
}

func (b *Builder) checkTwoPhaseCaching(ctx context.Context, step *Step, lookupKey digest.Digest) error {
	if log.V(1) {
		clog.Infof(ctx, "two phase cache: lookup=%s", lookupKey)
	}
	ocmd := step.cmd
	started := time.Now()
	step.metrics.CacheStartTime = IntervalMetric(started.Sub(b.start))
	defer func() {
		step.metrics.CacheTime = IntervalMetric(time.Since(started))
	}()

	nactions := 0
	for action, err := range b.actionCacheMap.List(ctx, lookupKey) {
		nactions++
		if err != nil {
			clog.Warningf(ctx, "list actions: %v", err)
			break
		}
		inputs, outputs, err := b.matchAction(ctx, step, action)
		if err != nil {
			clog.Infof(ctx, "mismatch action %s: %v", action, err)
			continue
		}
		if log.V(1) {
			actionDigest, err := digest.FromProtoMessage(action)
			clog.Infof(ctx, "match action %s => %s: %v", action, actionDigest, err)
		}
		step.cmd = ocmd.Clone()
		// use the same inputs, outputs as action.
		step.cmd.Inputs = inputs
		step.cmd.Outputs = outputs
		if step.cmd.Depfile != "" {
			// but need to delete depfile from outputs.
			// depfile is added in AllOutputs.
			step.cmd.Outputs = slices.DeleteFunc(step.cmd.Outputs, func(s string) bool {
				return s == step.cmd.Depfile
			})
		}
		if log.V(2) {
			clog.Infof(ctx, "inputs %q", step.cmd.Inputs)
			clog.Infof(ctx, "outputs %q", step.cmd.Outputs)
		}
		step.cmd.Pure = true
		err = b.execRemoteCache(ctx, step)
		if err != nil {
			// cache miss
			clog.Warningf(ctx, "cache miss: %v", err)
			step.cmd = ocmd
			continue
		}
		// cache hit
		if log.V(1) {
			clog.Infof(ctx, "cache hit in two phase caching")
		}
		step.metrics.TwoPhaseCachingActions = nactions
		return nil
	}
	step.cmd = ocmd
	step.metrics.TwoPhaseCachingActions = nactions
	return fmt.Errorf("cache miss %d for %s", nactions, lookupKey)
}

func (b *Builder) matchAction(ctx context.Context, step *Step, action *rpb.Action) (inputs, outputs []string, retErr error) {
	ctx, span := trace.NewSpan(ctx, "twophasecaching-match-action")
	defer span.Close(nil)
	cmdDigest := digest.FromProto(action.GetCommandDigest())
	cmd := &rpb.Command{}
	err := b.reapiclient.Proto(ctx, cmdDigest, cmd)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to fetch command for %s: %w", cmdDigest, err)
	}
	// check command line
	if !slices.Equal(step.cmd.Args, cmd.GetArguments()) {
		return nil, nil, fmt.Errorf("arguments mismatch with %s", cmdDigest)
	}
	if step.cmd.WorkDir != cmd.GetWorkingDirectory() {
		return nil, nil, fmt.Errorf("working_dir mismatch %q != %q", step.cmd.WorkDir, cmd.GetWorkingDirectory())
	}
	// TODO: check environment variables

	for _, output := range cmd.GetOutputFiles() {
		outputs = append(outputs, b.path.MaybeFromRelative(ctx, output))
	}
	for _, output := range cmd.GetOutputPaths() {
		outputs = append(outputs, b.path.MaybeFromRelative(ctx, output))
	}

	// check input root
	inputRootDigest := digest.FromProto(action.GetInputRootDigest())
	inputs, err = b.matchInputRoot(ctx, inputRootDigest)
	if err != nil {
		return nil, nil, fmt.Errorf("input_root mismatch with %s: %w", inputRootDigest, err)
	}
	return inputs, outputs, nil
}

func (b *Builder) matchInputRoot(ctx context.Context, inputRootDigest digest.Digest) ([]string, error) {
	ctx, span := trace.NewSpan(ctx, "twophasecaching-match-input-root")
	defer span.Close(nil)
	var inputs []string
	err := b.reapiclient.WalkDir(ctx, inputRootDigest, func(dname string, dir *rpb.Directory) error {
		if log.V(2) {
			clog.Infof(ctx, "walkdir dir %q: %v", dname, dir)
		}
		m := make(map[string]merkletree.Entry)
		var names []string
		for _, file := range dir.Files {
			name := filepath.ToSlash(filepath.Join(dname, file.Name))
			names = append(names, name)
			m[name] = merkletree.Entry{
				Name:         name,
				Data:         digest.NewData(nil, digest.FromProto(file.Digest)),
				IsExecutable: file.IsExecutable,
			}
		}
		for _, dir := range dir.Directories {
			name := filepath.ToSlash(filepath.Join(dname, dir.Name))
			names = append(names, name)
			m[name] = merkletree.Entry{
				Name: name,
			}
		}
		for _, symlink := range dir.Symlinks {
			name := filepath.ToSlash(filepath.Join(dname, symlink.Name))
			names = append(names, name)
			m[name] = merkletree.Entry{
				Name:   name,
				Target: symlink.Target,
			}
		}
		if log.V(2) {
			clog.Infof(ctx, "walkdir check %q", names)
		}
		// entries from workspace root to get symlink correctly.
		ents, err := b.hashFS.Entries(ctx, b.path.WorkspaceRoot, names)
		if err != nil {
			return fmt.Errorf("entries: %w", err)
		}
		if log.V(2) {
			clog.Infof(ctx, "walkdir entries %v", ents)
		}
		for _, ent := range ents {
			e, ok := m[ent.Name]
			if !ok {
				return fmt.Errorf("missing %s in %s", ent.Name, dname)
			}
			if !e.Data.IsZero() {
				// want file
				if ent.Data.Digest() != e.Data.Digest() {
					return fmt.Errorf("mismatch %s in %s: digest local:%s != want:%s", ent.Name, dname, ent.Data.Digest(), e.Data.Digest())
				}
				if ent.IsExecutable != e.IsExecutable {
					return fmt.Errorf("mismatch %s in %s: is_executable local:%t != want:%t", ent.Name, dname, ent.IsExecutable, e.IsExecutable)
				}
				continue
			}
			if e.Target != "" {
				// want symlink
				if ent.Target != e.Target {
					return fmt.Errorf("mismatch %s in %s: target local:%q != want:%q", ent.Name, dname, ent.Target, e.Target)
				}
				continue
			}
			// want dir
			if !ent.Data.IsZero() {
				return fmt.Errorf("mismatch %s in %s: local digest:%s want:dir", ent.Name, dname, ent.Data.Digest())
			}
			if ent.Target != "" {
				return fmt.Errorf("mismatch %s in %s: local symlink:%q want:dir", ent.Name, dname, ent.Target)
			}
		}
		if log.V(2) {
			clog.Infof(ctx, "walkdir dir %q: match", dname)
		}
		inputs = append(inputs, names...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return inputs, nil
}

func (b *Builder) addActionInCache(ctx context.Context, lookupKey digest.Digest, step *Step) error {
	ctx, span := trace.NewSpan(ctx, "twophasecaching-add-action-in-cache")
	defer span.Close(nil)
	if log.V(1) {
		clog.Infof(ctx, "two phase cache: add cache")
	}
	// store in cache
	b.cacheWrite(ctx, step)
	// TODO: error handling?

	// associate action to lookupKey.
	clog.Infof(ctx, "two phase cache: add lookup=%s action=%s", lookupKey, step.cmd.ActionDigest())
	return b.actionCacheMap.Add(ctx, lookupKey, step.cmd.ActionDigest())
}

type localActionCacheMap struct {
	dir         string
	reapiclient *reapi.Client
}

// -- experiment implementation using local disk

// TODO: use RBE ActionCache new methods

func (m localActionCacheMap) Add(ctx context.Context, lookupKey, action digest.Digest) error {
	ctx, span := trace.NewSpan(ctx, "local-action-cache-map-add")
	defer span.Close(nil)

	if lookupKey.IsZero() {
		return errors.New("lookupkey is zero digest")
	}
	if action.IsZero() {
		return errors.New("action is zero digest")
	}
	fname := filepath.Join(m.dir, fmt.Sprintf("%s-%d", lookupKey.Hash, lookupKey.SizeBytes), fmt.Sprintf("%s-%d", action.Hash, action.SizeBytes))
	err := os.MkdirAll(filepath.Dir(fname), 0755)
	if err != nil {
		return fmt.Errorf("mkdir for %q: %w", fname, err)
	}
	err = os.WriteFile(fname, nil, 0644)
	if err != nil {
		return fmt.Errorf("add %q in action cache map: %w", action, err)
	}
	return nil
}

func (m localActionCacheMap) List(ctx context.Context, lookupKey digest.Digest) iter.Seq2[*rpb.Action, error] {
	ctx, span := trace.NewSpan(ctx, "local-action-cache-map-list")
	defer span.Close(nil)

	dname := filepath.Join(m.dir, fmt.Sprintf("%s-%d", lookupKey.Hash, lookupKey.SizeBytes))
	d, err := os.Open(dname)
	if err != nil {
		return func(yield func(*rpb.Action, error) bool) {
			yield(nil, err)
		}
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return func(yield func(*rpb.Action, error) bool) {
			yield(nil, err)
		}
	}
	return func(yield func(*rpb.Action, error) bool) {
		for _, name := range names {
			d, err := digest.Parse(strings.Replace(name, "-", "/", 1))
			if err != nil {
				if !yield(nil, err) {
					return
				}
				continue
			}
			action := &rpb.Action{}
			err = m.reapiclient.Proto(ctx, d, action)
			if err != nil {
				if !yield(nil, err) {
					return
				}
				continue
			}
			if !yield(action, nil) {
				return
			}
		}
	}

}

// TODO: integrate cartfs

type externalTapFactory struct {
	tapCommand string
}

func newExternalTapFactory() (externalTapFactory, error) {
	s := os.Getenv("SISO_TAP_COMMAND")
	if s == "" {
		return externalTapFactory{}, errors.New("no SISO_TAP_COMMAND")
	}
	return externalTapFactory{
		tapCommand: s,
	}, nil
}

func (f externalTapFactory) New(ctx context.Context, b *Builder, executor execute.Executor) (execute.Executor, error) {
	if f.tapCommand == "" {
		return nil, fmt.Errorf("no external tap command. need SISO_TAP_COMMAND")
	}
	return &externalTapExecutor{
		b:          b,
		tapCommand: f.tapCommand,
		executor:   executor,
	}, nil
}

type externalTapExecutor struct {
	b           *Builder
	tapCommand  string
	executor    execute.Executor
	origInputs  []string
	origOutputs []string
	inputs      []string
	outputs     []string
}

func (t *externalTapExecutor) Run(ctx context.Context, cmd *execute.Cmd) error {
	cmd.StdoutWriter()
	cmd.StderrWriter()
	tapLogFile, err := os.CreateTemp("", fmt.Sprintf("tap-%s-*.json", cmd.ID))
	if err != nil {
		return err
	}
	defer func() {
		os.Remove(tapLogFile.Name())
	}()
	newCmd := &execute.Cmd{}
	*newCmd = *cmd
	newCmd.Args = append([]string{
		t.tapCommand,
		"--tap_output", tapLogFile.Name(),
		"--",
	}, cmd.Args...)
	err = t.executor.Run(ctx, newCmd)
	if err != nil {
		return err
	}
	cmd.SetActionResult(newCmd.ActionResult())
	t.origInputs = cmd.Inputs
	t.origOutputs = cmd.Outputs
	t.inputs, t.outputs, err = t.postProcess(ctx, tapLogFile.Name(), cmd)
	if err == nil {
		cmd.Pure = true
	}
	if log.V(2) {
		clog.Infof(ctx, "inputs %q", cmd.Inputs)
		clog.Infof(ctx, "outputs %q", cmd.Outputs)
	}
	return err
}

func (t *externalTapExecutor) postProcess(ctx context.Context, tapLogFileName string, cmd *execute.Cmd) (inputs, outputs []string, retErr error) {
	buf, err := os.ReadFile(tapLogFileName)
	if err != nil {
		return nil, nil, err
	}
	type tapOutput struct {
		Reads   []string `json:"reads,omitempty"`
		Writes  []string `json:"writes,omitempty"`
		Deletes []string `json:"deletes,omitempty"`
	}
	var tapData tapOutput
	err = json.Unmarshal(buf, &tapData)
	if err != nil {
		return nil, nil, err
	}
	// ignore out of workspace root
	// TODO: use with input root absolute path?
	// TODO: just use detected inputs?
	seen := make(map[string]bool)
	for _, input := range cmd.AllInputs() {
		seen[input] = true
	}
	for _, input := range tapData.Reads {
		rel, err := filepath.Rel(t.b.path.WorkspaceRoot, input)
		if err != nil {
			clog.Warningf(ctx, "reads relpath %q: %v", input, err)
			continue
		}
		if !filepath.IsLocal(rel) {
			continue
		}
		_, err = t.b.hashFS.Stat(ctx, t.b.path.WorkspaceRoot, rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		inputs = append(inputs, rel)
		if seen[rel] {
			continue
		}
		seen[rel] = true
		cmd.Inputs = append(cmd.Inputs, rel)
	}
	clear(seen)
	// need to use both original outputs and detected outputs.
	// it might not detect output for restat action.
	// it might detect unspecified outputs.
	for _, output := range cmd.AllOutputs() {
		seen[output] = true
	}
	for _, output := range tapData.Writes {
		rel, err := filepath.Rel(t.b.path.WorkspaceRoot, output)
		if err != nil {
			clog.Warningf(ctx, "writes relpath %q: %v", output, err)
			continue
		}
		if !filepath.IsLocal(rel) {
			continue
		}
		outputs = append(outputs, rel)
		if seen[rel] {
			continue
		}
		seen[rel] = true
		cmd.Outputs = append(cmd.Outputs, rel)
	}
	// TODO: handle deletes
	for _, del := range tapData.Deletes {
		rel, err := filepath.Rel(t.b.path.WorkspaceRoot, del)
		if err != nil {
			clog.Warningf(ctx, "deletes relpath %q: %v", del, err)
			continue
		}
		if !filepath.IsLocal(rel) {
			continue
		}
		_, err = t.b.hashFS.Stat(ctx, t.b.path.WorkspaceRoot, rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		clog.Infof(ctx, "delete %q", rel)
	}
	return inputs, outputs, nil
}

// TODO: implement?
// func (t *externalTapExecutor) logLocalExec(ctx context.Context, step *Step, dur time.Duration) error {
// }
