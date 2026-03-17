// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// The kt-devnull binary runs a gRPC server that implements the ByteStream Write RPC.
// All uploaded blobs are discarded. This is useful for benchmarking upload tools
// without needing a real REAPI backend.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync/atomic"
	"time"

	charmlog "github.com/charmbracelet/log"
	"google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"

	"go.chromium.org/build/kanatoko/bytesize"
	"go.chromium.org/build/kanatoko/slogutil"
)

var (
	listenAddr = flag.String("listen", ":50051", "The address to listen on")
)

// devnullServer implements bytestream.ByteStreamServer by discarding all data.
type devnullServer struct {
	bytestream.UnimplementedByteStreamServer

	blobCount atomic.Int64
	blobBytes atomic.Int64
}

func (s *devnullServer) Write(stream bytestream.ByteStream_WriteServer) error {
	var committed int64
	for {
		req, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		committed += int64(len(req.Data))
	}

	s.blobCount.Add(1)
	s.blobBytes.Add(committed)

	return stream.SendAndClose(&bytestream.WriteResponse{
		CommittedSize: committed,
	})
}

func main() {
	slog.SetDefault(slog.New(slogutil.NewRoundingHandler(charmlog.Default())))

	flag.Parse()

	lis, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		slog.Error("failed to listen", "addr", *listenAddr, "error", err)
		os.Exit(1)
	}

	srv := &devnullServer{}
	grpcServer := grpc.NewServer()
	bytestream.RegisterByteStreamServer(grpcServer, srv)

	// Log periodic stats in the background.
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		var prevBytes int64
		for {
			select {
			case <-ticker.C:
				curBytes := srv.blobBytes.Load()
				delta := curBytes - prevBytes
				prevBytes = curBytes
				size := bytesize.ByteSize(curBytes)
				slog.Info("stats",
					"blobs", srv.blobCount.Load(),
					"size", size,
					"speed", fmt.Sprintf("%s/s", bytesize.ByteSize(delta)),
				)
			case <-done:
				return
			}
		}
	}()

	// Handle graceful shutdown on interrupt.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	go func() {
		<-sigCh
		slog.Info("shutting down")
		grpcServer.GracefulStop()
	}()

	slog.Info("listening", "addr", lis.Addr())
	if err := grpcServer.Serve(lis); err != nil {
		close(done)
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
	close(done)

	size := bytesize.ByteSize(srv.blobBytes.Load())
	slog.Info("server stopped", "blobs", srv.blobCount.Load(), "size", size)
}
