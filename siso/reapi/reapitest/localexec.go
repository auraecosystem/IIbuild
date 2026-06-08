// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapitest

import (
	"context"
	"net"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/reflection"

	"go.chromium.org/build/kajiya/actioncache"
	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/capabilities"
	"go.chromium.org/build/kajiya/execution"
	"go.chromium.org/build/kajiya/execution/localexec"
	"go.chromium.org/build/kajiya/server"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/reapi"
)

// NewLocalExec starts an in-process kajiya server backed by kajiya's
// real localexec.Executor (in unsandboxed mode) and returns a reapi
// client connected to it. Actions submitted to the returned client
// are materialized into a sandbox dir on the host filesystem and
// executed via os/exec, then real disk outputs are uploaded back
// into the kajiya CAS.
//
// Unlike reapitest.New + Fake.ExecuteFunc, callers do not need to
// hand-build ActionResult protos. The remote action runs the same
// command the local executor would, against real input files. This
// is the closest we can get to a real RBE backend in tests without
// requiring an external server or nsjail.
//
// The unsandboxed kajiya executor runs commands directly on the host
// with no isolation. Use only with trusted test fixtures.
func NewLocalExec(ctx context.Context, t *testing.T) *reapi.Client {
	t.Helper()

	lis, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	t.Logf("kajiya local-exec reapi at %s", addr)

	dir := t.TempDir()
	serv := grpc.NewServer()
	cfg := server.Config{}
	capabilities.Register(serv, cfg)

	cas, err := blobstore.New(ctx, filepath.Join(dir, "cas"))
	if err != nil {
		lis.Close()
		t.Fatal(err)
	}
	blobstore.Register(serv, cas, cfg)

	ac, err := actioncache.New(ctx, filepath.Join(dir, "ac"), cas)
	if err != nil {
		lis.Close()
		t.Fatal(err)
	}
	if err := actioncache.Register(serv, ac, cas); err != nil {
		lis.Close()
		t.Fatal(err)
	}

	// Real kajiya local executor, but skip the nsjail requirement
	// so the test runs anywhere. Files strategy hardlinks input
	// files into the sandbox; the command runs in the sandbox via
	// os/exec without further isolation.
	exec, err := localexec.NewUnsandboxed(filepath.Join(dir, "exec"), cas, localexec.Files)
	if err != nil {
		lis.Close()
		t.Fatal(err)
	}
	if err := execution.Register(serv, exec, ac, cas); err != nil {
		lis.Close()
		t.Fatal(err)
	}
	reflection.Register(serv)

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		err := serv.Serve(lis)
		t.Logf("kajiya local-exec serve finished: %v", err)
	}()
	t.Cleanup(func() {
		serv.GracefulStop()
		lis.Close()
		<-closed
	})

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	opt := reapi.Option{
		Address:  addr,
		Instance: "projects/siso-test/instances/default_instance",
	}
	client, err := reapi.NewFromConn(ctx, opt, cred.Cred{}, conn, conn)
	if err != nil {
		t.Fatal(err)
	}
	return client
}
