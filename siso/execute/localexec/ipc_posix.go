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
	"path/filepath"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Addr is a default address.
var Addr = "unix:.siso_localexec"

// serverAddr returns a unique localexec-server address for the given id.
//
// It is a unix socket under os.TempDir(). The path must fit in sun_path
// (~104 bytes on darwin), so it deliberately avoids deep output directories.
func serverAddr(id string) (string, error) {
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("siso_le_%s.sock", id))
	// Leave headroom under the ~104 byte sun_path limit.
	if len(sock) > 100 {
		return "", fmt.Errorf("localexec: socket path too long (%d > 100): %s", len(sock), sock)
	}
	return "unix:" + sock, nil
}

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
	// grpc.NewClient is lazy (non-blocking); no WithBlock. Readiness is
	// surfaced by a probe in StartServer.
	return grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxClientRecvMsgSize)))
}
