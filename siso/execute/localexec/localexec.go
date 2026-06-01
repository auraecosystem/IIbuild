// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package localexec implements local command execution.
package localexec

import (
	"context"
	"path/filepath"
	"time"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/execute"
	pb "go.chromium.org/build/siso/execute/localexec/proto"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/o11y/trace"
	"go.chromium.org/build/siso/reapi/digest"
)

// WorkerName is a name used for worker of the cmd in action result.
const WorkerName = "local"

// DefaultExec is a default executor for localexec.
var DefaultExec LocalExec

// Run runs cmd with DefaultExec.
func Run(ctx context.Context, cmd *execute.Cmd) error {
	return DefaultExec.Run(ctx, cmd)
}

// LocalExec is executor with localexec server.
type LocalExec struct {
	Client *Client
}

// Run runs a cmd.
func (e LocalExec) Run(ctx context.Context, cmd *execute.Cmd) (err error) {
	ctx, span := trace.NewSpan(ctx, "local-exec")
	defer span.Close(nil)

	resp, err := e.Client.Execute(ctx, &pb.LocalExecRequest{
		Id:                   cmd.ID,
		Arguments:            cmd.Args,
		EnvironmentVariables: cmd.Env,
		WorkingDirectory:     filepath.Join(cmd.ExecRoot, cmd.Dir),
		NeedTrace:            cmd.FileTrace != nil,
	})
	if err != nil {
		return err
	}
	if cmd.FileTrace != nil {
		cmd.FileTrace.Inputs = resp.Trace.GetInputs()
		cmd.FileTrace.Outputs = resp.Trace.GetOutputs()
	}

	result := &rpb.ActionResult{
		ExitCode:  resp.ExitCode,
		StdoutRaw: resp.StdoutRaw,
		StderrRaw: resp.StderrRaw,
		ExecutionMetadata: &rpb.ExecutedActionMetadata{
			Worker:                      WorkerName,
			ExecutionStartTimestamp:     resp.Metadata.StartTimestamp,
			ExecutionCompletedTimestamp: resp.Metadata.CompletedTimestamp,
		},
	}
	cmd.StdoutWriter().Write(resp.StdoutRaw)
	cmd.StderrWriter().Write(resp.StderrRaw)
	cmd.SetActionResult(result)
	clog.Infof(ctx, "exit=%d stdout=%d stderr=%d metadata=%s trace=%t (%d+%d)", resp.ExitCode, len(resp.StdoutRaw), len(resp.StderrRaw), resp.Metadata, cmd.FileTrace != nil, len(resp.Trace.GetInputs()), len(resp.Trace.GetOutputs()))
	// log.Infof("%s stdout=%q", cmd, resp.StdoutRaw)
	// log.Infof("%s stderr=%q", cmd, resp.StderrRaw)
	if resp.ExitCode != 0 {
		return &execute.ExitError{ExitCode: int(resp.ExitCode)}
	}
	if cmd.HashFS == nil {
		return nil
	}
	entries, err := cmd.HashFS.LocalEntries(ctx, cmd.ExecRoot, cmd.AllOutputs())
	if err != nil {
		return err
	}

	clog.Infof(ctx, "output entries %d", len(entries))
	// TODO(b/254158307): calculate action digest if cmd is pure?
	cmd.HashFS.Update(ctx, cmd.ExecRoot, entries, time.Now(), cmd.CmdHash, digest.Digest{})
	if cmd.Depfile != "" {
		// forget depfile as it would miss in CAS in the next incremental build.
		cmd.HashFS.Forget(ctx, cmd.ExecRoot, []string{cmd.Depfile})
	}
	return nil
}
