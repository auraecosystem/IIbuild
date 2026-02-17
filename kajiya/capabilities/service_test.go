// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package capabilities

import (
	"context"
	"net"
	"slices"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// bufferSize is the size of the in-memory buffer.
const bufferSize = 1024 * 1024

// startTestServer sets up a gRPC server listening on a bufconn listener.
// It returns the listener (to dial to) and a cleanup function.
func startTestServer(t *testing.T) (*bufconn.Listener, func()) {
	t.Helper()

	// Create an in-memory listener
	lis := bufconn.Listen(bufferSize)

	// Create a standard gRPC server
	s := grpc.NewServer()

	// Register the service implementation
	Register(s)

	// Start serving in a background goroutine
	go func() {
		if err := s.Serve(lis); err != nil {
			t.Errorf("Failed to serve gRPC server: %v", err)
		}
	}()

	return lis, func() {
		s.Stop()
		err := lis.Close()
		if err != nil {
			t.Errorf("Failed to close bufnet listener: %v", err)
		}
	}
}

//goland:noinspection GoBoolExpressions
func TestGetCapabilities(t *testing.T) {
	// Start the server.
	lis, cleanup := startTestServer(t)
	defer cleanup()

	// Create a client that dials the in-memory listener.
	ctx := t.Context()
	conn, err := grpc.NewClient("passthrough://bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("Failed to dial bufnet: %v", err)
	}
	defer func(conn *grpc.ClientConn) {
		if err := conn.Close(); err != nil {
			t.Errorf("Failed to close gRPC client connection: %v", err)
		}
	}(conn)

	// Create the actual protobuf client.
	client := repb.NewCapabilitiesClient(conn)

	// Call the GetCapabilities RPC.
	req := &repb.GetCapabilitiesRequest{
		InstanceName: "test-instance",
	}
	resp, err := client.GetCapabilities(ctx, req)
	if err != nil {
		t.Fatalf("GetCapabilities RPC failed: %v", err)
	}
	if resp == nil {
		t.Fatal("GetCapabilities returned nil response")
	}

	// Kajiya only supports API version 2.0 for now.
	if resp.LowApiVersion == nil || resp.LowApiVersion.Major != 2 || resp.LowApiVersion.Minor != 0 {
		t.Errorf("Expected LowApiVersion to be 2.0, got %v", resp.LowApiVersion)
	}
	if resp.HighApiVersion == nil || resp.HighApiVersion.Major != 2 || resp.HighApiVersion.Minor != 0 {
		t.Errorf("Expected HighApiVersion to be 2.0, got %v", resp.HighApiVersion)
	}

	// Check the cache capabilities.
	cacheCaps := resp.CacheCapabilities
	if cacheCaps == nil {
		t.Fatal("CacheCapabilities is nil")
	}

	// Cache supports the SHA256 digest function.
	if got, want := cacheCaps.DigestFunctions, []repb.DigestFunction_Value{repb.DigestFunction_SHA256}; !slices.Equal(got, want) {
		t.Errorf("CacheCapabilities.DigestFunctions = %v, want %v", got, want)
	}

	// CAS supports Zstd for blob compression.
	if got, want := cacheCaps.SupportedCompressors, []repb.Compressor_Value{repb.Compressor_IDENTITY, repb.Compressor_ZSTD}; !slices.Equal(got, want) {
		t.Errorf("CacheCapabilities.SupportedCompressors = %v, want %v", got, want)
	}

	// Check the execution capabilities
	execCaps := resp.ExecutionCapabilities
	if execCaps == nil {
		t.Fatal("ExecutionCapabilities is nil")
	}

	// Execution is enabled.
	if got, want := execCaps.ExecEnabled, true; got != want {
		t.Errorf("ExecEnabled is %v, expected %v", got, want)
	}

	// Execution supports the SHA256 digest function.
	if got, want := execCaps.DigestFunction, repb.DigestFunction_SHA256; got != want {
		t.Errorf("DigestFunction = %v, want %v", got, want)
	}
	if got, want := execCaps.DigestFunctions, []repb.DigestFunction_Value{repb.DigestFunction_SHA256}; !slices.Equal(got, want) {
		t.Errorf("DigestFunctions = %v, got %v", got, want)
	}
}
