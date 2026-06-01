// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build windows

package localexec

import (
	"context"
	"net"
	"strings"

	winio "github.com/Microsoft/go-winio"
	"google.golang.org/grpc"
)

// Addr is default addr.
// XXX: include cwd info?
var Addr = "pipe://.gomax_ipc"

func listen(ctx context.Context, addr string) (net.Listener, error) {
	if strings.HasPrefix(addr, "pipe://") {
		address := `\\.\pipe\` + strings.TrimPrefix(addr, "pipe://")
		return winio.ListenPipe(address, &winio.PipeConfig{
			InputBufferSize:  64 * 1024,
			OutputBufferSize: 128 * 1024,
		})
	}
	network := "tcp"
	address := strings.TrimPrefix(addr, "tcp://")
	return net.Listen(network, address)
}

// DialContext connects to the serverAddress for grpc.
// if serverAddr is `pipe://<addr>`, it connects to named pipe (`\\.\\pipe\<addr>`).
func dial(ctx context.Context, addr string) (*grpc.ClientConn, error) {
	if strings.HasPrefix(addr, "pipe://") {
		addr := `\\.\pipe\` + strings.TrimPrefix(addr, "pipe://")
		return grpc.DialContext(ctx, addr, grpc.WithInsecure(), grpc.WithBlock(),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return winio.DialPipeContext(ctx, addr)
			}))
	}
	return grpc.DialContext(ctx, addr, grpc.WithInsecure(), grpc.WithBlock(), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxClientRecvMsgSize)))

}
