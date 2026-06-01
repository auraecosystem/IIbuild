// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build windows

package localexec

import (
	"context"
	"fmt"
	"net"
	"strings"

	winio "github.com/Microsoft/go-winio"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Addr is default addr.
var Addr = "pipe://siso_localexec"

// serverAddr returns a unique localexec-server address (a named pipe) for
// the given id.
func serverAddr(id string) (string, error) {
	return fmt.Sprintf("pipe://siso_le_%s", id), nil
}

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

// dial connects to addr for grpc.
// If addr is `pipe://<name>`, it connects to the named pipe
// (`\\.\pipe\<name>`) via a custom dialer.
func dial(ctx context.Context, addr string) (*grpc.ClientConn, error) {
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxClientRecvMsgSize)),
	}
	if strings.HasPrefix(addr, "pipe://") {
		pipe := `\\.\pipe\` + strings.TrimPrefix(addr, "pipe://")
		opts = append(opts, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return winio.DialPipeContext(ctx, pipe)
		}))
		// passthrough:/// bypasses the name resolver so the custom dialer
		// is used as-is. grpc.NewClient is lazy (non-blocking).
		return grpc.NewClient("passthrough:///"+pipe, opts...)
	}
	return grpc.NewClient(addr, opts...)
}
