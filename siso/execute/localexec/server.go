// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"syscall"
	"time"

	log "github.com/golang/glog"
	pb "go.chromium.org/build/siso/execute/localexec/proto"
	"go.chromium.org/build/siso/sync/semaphore"
	"go.chromium.org/build/siso/toolsupport/straceutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TraceEnabled returns whether file trace is enabled or not.
func TraceEnabled(ctx context.Context) bool {
	return straceutil.Available(ctx)
}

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
	var opts []grpc.ServerOption
	s := &Server{
		listener: listener,
		g:        grpc.NewServer(opts...),
	}
	pb.RegisterLocalExecServiceServer(s.g, s.s)
	return s, nil
}

// Run runs localexec server.
func (s *Server) Run() error {
	s.g.Serve(s.listener)
	return nil
}

// http://b/278658064 windows: fork/exec: Not enough memory resources are available to process this command.
var forkSema = semaphore.New("fork", runtime.NumCPU())

// Execute executes a cmd.
func (server) Execute(ctx context.Context, req *pb.LocalExecRequest) (*pb.LocalExecResponse, error) {
	if len(req.Arguments) == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "no arguments")
	}
	cmd := exec.CommandContext(ctx, req.Arguments[0], req.Arguments[1:]...)
	cmd.Env = req.EnvironmentVariables
	cmd.Dir = req.WorkingDirectory
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	s := time.Now()
	var err error
	var trace *pb.LocalExecTrace
	if req.NeedTrace {
		if !TraceEnabled(ctx) {
			return &pb.LocalExecResponse{}, status.Errorf(codes.InvalidArgument, "trace is unavailable")
		}
		trace = &pb.LocalExecTrace{}
		st := straceutil.New(ctx, req.Id, cmd)
		cmd = st.Cmd(ctx)
		err = forkSema.Do(ctx, func(ctx context.Context) error {
			return cmd.Start()
		})
		if err == nil {
			err = cmd.Wait()
		}
		if err == nil {
			trace.Inputs, trace.Outputs, err = st.PostProcess(ctx)
			if err != nil {
				err = fmt.Errorf("failed to postprocess: %w", err)
			}
		}
		st.Close(ctx)
		log.V(1).Infof("%s server trace=%t %d+%d %v", req.Id, req.NeedTrace, len(trace.Inputs), len(trace.Outputs), err)
	} else {
		err = forkSema.Do(ctx, func(ctx context.Context) error {
			return cmd.Start()
		})
		if err == nil {
			err = cmd.Wait()
		}
		log.V(1).Infof("%s server trace=false %v", req.Id, err)
	}
	e := time.Now()

	resp := &pb.LocalExecResponse{
		Metadata: &pb.LocalExecMetadata{},
		Trace:    trace,
	}
	resp.ExitCode = exitCode(err)
	resp.StdoutRaw = stdout.Bytes()
	resp.StderrRaw = stderr.Bytes()
	if resp.ExitCode != 0 {
		resp.StderrRaw = append(resp.StderrRaw, []byte(fmt.Sprintf("\ncmd: %q env: %q dir: %q error: %v", cmd.Args, cmd.Env, cmd.Dir, err))...)
	}

	resp.Metadata.StartTimestamp = timestamppb.New(s)
	resp.Metadata.CompletedTimestamp = timestamppb.New(e)

	setUsageMetadata(cmd.ProcessState, resp.Metadata)
	return resp, nil
}

func exitCode(err error) int32 {
	if err == nil {
		return 0
	}
	var eerr *exec.ExitError
	if !errors.As(err, &eerr) {
		return 1
	}
	if eerr == nil {
		return 0
	}
	if w, ok := eerr.ProcessState.Sys().(syscall.WaitStatus); ok {
		return int32(w.ExitStatus())
	}
	return 1
}
