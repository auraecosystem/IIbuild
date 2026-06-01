// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !windows

package localexec

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"google.golang.org/grpc"
)

// Addr is a default address.
var Addr = "unix:.gomax_ipc"

func listen(ctx context.Context, addr string) (net.Listener, error) {
	network := "tcp"
	if strings.HasPrefix(addr, "unix:") {
		network = "unix"
		addr = strings.TrimPrefix(addr, "unix:")
		if _, err := os.Stat(addr); err == nil {
			if err := os.RemoveAll(addr); err != nil {
				return nil, fmt.Errorf("failed to remove socket file %q: %v", addr, err)
			}
		}
	} else {
		addr = strings.TrimPrefix(addr, "tcp://")
	}
	return net.Listen(network, addr)
}

func dial(ctx context.Context, addr string) (*grpc.ClientConn, error) {
	return grpc.DialContext(ctx, addr, grpc.WithInsecure(), grpc.WithBlock(), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxClientRecvMsgSize)))

}
