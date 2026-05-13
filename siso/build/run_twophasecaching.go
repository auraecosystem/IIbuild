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
	"strings"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/execute"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
)

type actionCacheMap interface {
	Add(context.Context, digest.Digest, digest.Digest) error
	List(context.Context, digest.Digest) iter.Seq2[*rpb.Action, error]
}

type tapFactory interface {
	New(context.Context, *Builder, execute.Executor) (execute.Executor, error)
}

func (b *Builder) runTwoPhaseCaching(ctx context.Context, step *Step) error {
	dedupInputs(ctx, step.cmd)

	lookupKey, err := b.computePartialActionDigest(ctx, step)
	if err != nil {
		clog.Warningf(ctx, "failed to compute lookup key: %v", err)
		return b.execLocal(ctx, step)
	}
	cmdDigest, err := step.cmd.CommandDigest(ctx, nil)
	if err != nil {
		clog.Warningf(ctx, "failed to compute command digest: %v", err)
		return b.execLocal(ctx, step)
	}
	clog.Infof(ctx, "two phase cache: lookup=%s cmd=%s", lookupKey, cmdDigest)

	for action, err := range b.actionCacheMap.List(ctx, lookupKey) {
		if err != nil {
			clog.Warningf(ctx, "list actions: %v", err)
			break
		}
		if !b.matchAction(ctx, cmdDigest, action) {
			continue
		}
		err := b.execRemoteCache(ctx, step)
		if err != nil {
			// cache miss
			continue
		}
		// cache hit
		return nil
	}
	clog.Infof(ctx, "two phase cache: cache miss")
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

func (b *Builder) matchAction(ctx context.Context, cmdDigest digest.Digest, action *rpb.Action) bool {
	// check command
	if digest.FromProto(action.GetCommandDigest()) != cmdDigest {
		return false
	}
	// check input root
	return b.matchInputRoot(ctx, action.GetInputRootDigest())
}

func (b *Builder) matchInputRoot(ctx context.Context, inputRoot *rpb.Digest) bool {
	// TODO
	return true
}

func (b *Builder) addActionInCache(ctx context.Context, lookupKey digest.Digest, step *Step) error {
	clog.Infof(ctx, "two phase cache: add cache")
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

func (m localActionCacheMap) Add(ctx context.Context, lookupKey, action digest.Digest) error {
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
	b               *Builder
	tapCommand      string
	executor        execute.Executor
	inputs, outputs []string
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
	t.inputs, t.outputs, err = t.postProcess(ctx, tapLogFile.Name(), cmd)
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
	seen := make(map[string]bool)
	for _, input := range cmd.AllInputs() {
		seen[input] = true
	}
	for _, input := range tapData.Reads {
		rel, err := filepath.Rel(t.b.path.WorkspaceRoot, input)
		if err != nil {
			clog.Warningf(ctx, "relpath %q: %v", input, err)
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
	for _, output := range cmd.AllOutputs() {
		seen[output] = true
	}
	for _, output := range tapData.Writes {
		rel, err := filepath.Rel(t.b.path.WorkspaceRoot, output)
		if err != nil {
			clog.Warningf(ctx, "relpath %q: %v", output, err)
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
	// TODO: handle delets
	clog.Infof(ctx, "deletes %q", tapData.Deletes)
	return inputs, outputs, nil
}

// TODO: implement?
// func (t *externalTapExecutor) logLocalExec(ctx context.Context, step *Step, dur time.Duration) error {
// }
