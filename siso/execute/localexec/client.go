// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"context"
	"errors"
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/execute"
	pb "go.chromium.org/build/siso/execute/localexec/proto"
)

// llvm cmake returns huge stdout
//
//	received message larger than max (14826908 vs. 4194304)
const maxClientRecvMsgSize = 32 * 1024 * 1024

// Client is a localexec client.
type Client struct {
	conn   *grpc.ClientConn
	client pb.LocalExecServiceClient
}

// NewClient creates a new client connected to the localexec server at addr.
func NewClient(ctx context.Context, addr string) (*Client, error) {
	conn, err := dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	return &Client{
		conn:   conn,
		client: pb.NewLocalExecServiceClient(conn),
	}, nil
}

// Close closes the client.
func (c *Client) Close() {
	if c != nil && c.conn != nil {
		c.conn.Close()
	}
}

// Execute runs cmd in the localexec server and returns its ActionResult.
//
// Cancellation crosses the gRPC boundary: cancelling ctx cancels the
// server-side Execute, which triggers exec.CommandContext's graceful cancel
// (SIGINT then SIGKILL) in run().
func (c *Client) Execute(ctx context.Context, cmd *execute.Cmd) (*rpb.ActionResult, error) {
	req := &pb.LocalExecRequest{
		Id:                   cmd.ID,
		Arguments:            cmd.Args,
		EnvironmentVariables: cmd.Env,
		WorkingDirectory:     filepath.Join(cmd.WorkspaceRoot, cmd.WorkDir),
	}
	if cmd.OOMScoreAdj != nil {
		req.OomScoreAdj = proto.Int32(int32(*cmd.OOMScoreAdj))
	}
	resp, err := c.client.Execute(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		// non-ExitError process error (spawn failure / cancellation).
		return nil, errors.New(resp.Error)
	}
	res := &rpb.ActionResult{}
	if err := proto.Unmarshal(resp.ActionResult, res); err != nil {
		return nil, err
	}
	// Mirror stdout/stderr into the cmd's buffers so callers reading
	// cmd.Stdout()/cmd.Stderr() (e.g. gccutil/msvcutil dep-scans) still work.
	cmd.StdoutWriter().Write(res.StdoutRaw)
	cmd.StderrWriter().Write(res.StderrRaw)
	return res, nil
}
