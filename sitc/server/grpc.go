// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package server

import (
	"google.golang.org/grpc"

	"go.chromium.org/build/siso/toolsupport/cartfsutil"
)

// grpcMaxConcurrent bounds the header burst a client can put on the wire, so
// that it fits into the socket buffer along with a full HTTP/2 window. The
// window sizes come from the cartfs client and must not be changed here.
const grpcMaxConcurrent = 128

// NewGRPCServer returns the gRPC server used by sitc-vfs.
func NewGRPCServer() *grpc.Server {
	return grpc.NewServer(
		grpc.InitialWindowSize(cartfsutil.InitialWindowSize),
		grpc.InitialConnWindowSize(cartfsutil.InitialConnWindowSize),
		grpc.MaxConcurrentStreams(grpcMaxConcurrent),
	)
}
