// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package shutdownextension

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/extension"
)

var kill = func() {
	proc, err := os.FindProcess(syscall.Getpid())
	if err != nil {
		log.Printf("Failed to find process: %v", err)
		return
	}
	// Kill works on all platforms
	if err := proc.Kill(); err != nil {
		log.Printf("Failed to kill process: %v", err)
	}
}

type shutdownExtension struct {
	config   *Config
	settings extension.Settings
	server   *http.Server
}

func (s *shutdownExtension) Start(ctx context.Context, host component.Host) error {
	listener, err := net.Listen("tcp", s.config.Endpoint)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc(s.config.ShutdownPath, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("shutdown requested"))
		go func() {
			// Adding a small delay to allow the HTTP response to be sent
			time.Sleep(100 * time.Millisecond)
			kill()
		}()
	})

	s.server = &http.Server{
		Handler: mux,
	}

	go func() {
		if err := s.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			componentstatus.ReportStatus(host, componentstatus.NewFatalErrorEvent(err))
		}
	}()
	return nil
}

func (s *shutdownExtension) Shutdown(_ context.Context) error {
	if s.server == nil {
		return nil
	}
	return s.server.Close()
}
