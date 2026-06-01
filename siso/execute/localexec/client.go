// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"context"

	pb "go.chromium.org/build/siso/execute/localexec/proto"
	"google.golang.org/grpc"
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

// NewClient creates a new client.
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

// Execute executes a cmd.
func (c *Client) Execute(ctx context.Context, req *pb.LocalExecRequest) (*pb.LocalExecResponse, error) {
	if c == nil || c.client == nil {
		var s server
		return s.Execute(ctx, req)
	}
	return c.client.Execute(ctx, req)
}
