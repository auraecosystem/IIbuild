// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package main implements a verification client for Siso FUSE gRPC server.
package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"
)

func main() {
	var addr string
	if len(os.Args) > 1 {
		mountPoint := os.Args[1]
		endpointFile := filepath.Join(mountPoint, ".siso_vfs_endpoint")
		endpointBytes, err := os.ReadFile(endpointFile)
		if err != nil {
			log.Fatalf("Client: Failed to read endpoint file %s: %v", endpointFile, err)
		}
		addr = strings.TrimSpace(string(endpointBytes))
	} else {
		// Fallback to legacy port file for backward compatibility
		portFile := "/tmp/siso-vfs.port"
		portBytes, err := os.ReadFile(portFile)
		if err != nil {
			log.Fatalf("Client: Failed to read port file: %v", err)
		}
		port := strings.TrimSpace(string(portBytes))
		addr = "localhost:" + port
	}

	log.Printf("Client: Connecting to Siso FUSE gRPC server on %s...", addr)
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatalf("Client: Failed to connect: %v", err)
	}
	defer conn.Close()

	client := pb.NewCartfsClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	log.Println("Client: Sending RegisterFilesRequest...")
	req := &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path: "dynamic_dir/dynamic_input.txt",
				Hash: "deadbeef00000000000000000000000000000000000000000000000000000000",
				Size: 18,
			},
		},
	}

	res, err := client.RegisterFiles(ctx, req)
	if err != nil {
		log.Fatalf("Client: RegisterFiles RPC failed: %v", err)
	}

	if len(res.Errors) > 0 {
		for _, regErr := range res.Errors {
			log.Printf("Client: Error registering %s: %s", regErr.Path, regErr.ErrorMessage)
		}
		log.Fatalf("Client: Registration failed with errors")
	}

	log.Println("Client: RegisterFiles RPC succeeded!")
}
