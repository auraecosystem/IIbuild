// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"context"
	"errors"
	"net"
	"os/exec"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/execute"
	pb "go.chromium.org/build/siso/execute/localexec/proto"
)

// maxServerMsgSize must match maxClientRecvMsgSize. llvm cmake produces
// 14MB+ stdout, which would otherwise blow the default 4MB gRPC limit.
const maxServerMsgSize = maxClientRecvMsgSize

// Server is a server of localexec.
type Server struct {
	listener net.Listener
	g        *grpc.Server
	s        server
}

type server struct {
	pb.UnimplementedLocalExecServiceServer
}

// NewServer creates new server at addr.
func NewServer(ctx context.Context, addr string) (*Server, error) {
	listener, err := listen(ctx, addr)
	if err != nil {
		return nil, err
	}
	s := &Server{
		listener: listener,
		g: grpc.NewServer(
			grpc.MaxRecvMsgSize(maxServerMsgSize),
			grpc.MaxSendMsgSize(maxServerMsgSize),
		),
	}
	pb.RegisterLocalExecServiceServer(s.g, s.s)
	return s, nil
}

// Run runs localexec server.
func (s *Server) Run() error {
	return s.g.Serve(s.listener)
}

// Stop gracefully stops the server.
func (s *Server) Stop() {
	s.g.GracefulStop()
}

// Execute runs the requested command via the shared run() and returns the
// marshaled ActionResult. The client (which holds HashFS) records outputs
// from local disk after this returns.
func (server) Execute(ctx context.Context, req *pb.LocalExecRequest) (*pb.LocalExecResponse, error) {
	if len(req.Arguments) == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "no arguments")
	}
	// Reconstruct a minimal Cmd. WorkspaceRoot is empty so that run()'s
	// filepath.Join(WorkspaceRoot, WorkDir) == WorkingDirectory. Console is
	// false (console commands never go through the server) and HashFS is nil
	// (the server never touches hashfs).
	cmd := &execute.Cmd{
		ID:      req.Id,
		Args:    req.Arguments,
		Env:     req.EnvironmentVariables,
		WorkDir: req.WorkingDirectory,
	}
	if req.OomScoreAdj != nil {
		v := int(req.GetOomScoreAdj())
		cmd.OOMScoreAdj = &v
	}
	res, err := run(ctx, cmd)
	resp := &pb.LocalExecResponse{}
	if res != nil {
		b, merr := proto.Marshal(res)
		if merr != nil {
			return nil, status.Errorf(codes.Internal, "failed to marshal action result: %v", merr)
		}
		resp.ActionResult = b
	}
	// run() returns a non-nil err only for non-ExitError process errors
	// (spawn failure / cancellation); ExitError is folded into
	// action_result.exit_code (code >= 0 => err = nil in run()).
	if err != nil {
		// Defensive: ExitError should already be nil'd by run(), but never
		// leak one into resp.Error.
		if _, ok := errors.AsType[*exec.ExitError](err); !ok {
			resp.Error = err.Error()
		}
	}
	return resp, nil
}
