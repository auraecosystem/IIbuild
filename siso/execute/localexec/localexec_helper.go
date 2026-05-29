// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package localexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/execute"
	epb "go.chromium.org/build/siso/execute/proto"
)

// spawnHelper launches one helper on first use and reuses it for the build, so
// the large-heap siso never fork()s. A package var so tests can substitute one.
var spawnHelper = sync.OnceValues(launchSpawnHelper)

// errTestNoHelper signals (only under `go test`) that runViaHelper should
// run the action in-process instead of via a helper.
var errTestNoHelper = errors.New("spawn helper not auto-launched under go test")

func launchSpawnHelper() (*client, error) {
	// Never auto-launch under `go test`: re-exec'ing an arbitrary test binary has
	// no spawn-helper subcommand and would re-run the whole suite (fork bomb).
	if testing.Testing() {
		return nil, errTestNoHelper
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return launch(exe)
}

// StartHelper eagerly starts the spawn helper.
func StartHelper(ctx context.Context) error {
	_, err := spawnHelper()
	if errors.Is(err, errTestNoHelper) {
		// Under `go test` there is no helper subcommand; actions run in-process,
		// so this is the expected state, not a failure.
		return nil
	}
	if err != nil {
		return fmt.Errorf("spawn helper: %w", err)
	}
	return nil
}

// runViaHelper runs cmd through the spawn helper. If the helper can't start
// it fails hard rather than silently fork the large heap (no in-process fallback).
func runViaHelper(ctx context.Context, cmd *execute.Cmd) (*rpb.ActionResult, error) {
	c, err := spawnHelper()
	if err != nil {
		if errors.Is(err, errTestNoHelper) {
			// Test binaries can't host the helper, so tests run
			// in-process.
			return run(ctx, cmd)
		}
		return nil, fmt.Errorf("spawn helper unavailable: %w", err)
	}

	var oomScoreAdj *int32
	if cmd.OOMScoreAdj != nil {
		v := int32(*cmd.OOMScoreAdj)
		oomScoreAdj = &v
	}
	req := &epb.SpawnRequest{
		Id:            cmd.ID,
		Args:          cmd.Args,
		Env:           cmd.Env,
		WorkspaceRoot: cmd.WorkspaceRoot,
		WorkDir:       cmd.WorkDir,
		OomScoreAdj:   oomScoreAdj,
	}
	res, err := c.Run(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("spawn helper: %w", err)
	}

	// The helper buffered the child's output and returned it inline; copy it into
	// cmd's buffers so callers reading cmd.Stdout()/Stderr() see it (mirrors the
	// remote-exec path in remoteexec.go and the cache path in cache.go).
	if len(res.StdoutRaw) > 0 {
		cmd.StdoutWriter().Write(res.StdoutRaw)
	}
	if len(res.StderrRaw) > 0 {
		cmd.StderrWriter().Write(res.StderrRaw)
	}
	return res, nil
}
