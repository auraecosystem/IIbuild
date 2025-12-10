// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build windows

package namedpipemetricsreceiver

import (
	"context"
	"fmt"
	"io"
	"net"

	"github.com/Microsoft/go-winio"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"
)

type pipeReceiver struct {
	path              string
	next              consumer.Metrics
	telemetrySettings component.TelemetrySettings
	listener          net.Listener
	cancelFunc        context.CancelFunc
}

func newReceiver(cfg *Config, next consumer.Metrics, telemetrySettings component.TelemetrySettings) (receiver.Metrics, error) {
	return &pipeReceiver{
			path:              cfg.Path,
			next:              next,
			telemetrySettings: telemetrySettings,
		},
		nil
}

func (r *pipeReceiver) Start(ctx context.Context, host component.Host) error {
	ctx, r.cancelFunc = context.WithCancel(ctx)
	listener, err := winio.ListenPipe(r.path, nil)
	if err != nil {
		return fmt.Errorf("failed to start named pipe listener: %w", err)
	}
	r.listener = listener
	go r.listenLoop(ctx)
	return nil
}

func (r *pipeReceiver) Shutdown(ctx context.Context) error {
	if r.cancelFunc != nil {
		r.cancelFunc()
	}
	if r.listener != nil {
		return r.listener.Close()
	}
	return nil
}

func (r *pipeReceiver) listenLoop(ctx context.Context) {
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				// We are shutting down.
				return
			}
			r.telemetrySettings.Logger.Error("Failed to accept connection from named pipe", zap.Error(err))
			continue
		}
		go r.handleConn(ctx, conn)
	}
}

func (r *pipeReceiver) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	for {
		buf, err := io.ReadAll(conn)
		if err != nil {
			if err != io.EOF {
				r.telemetrySettings.Logger.Error("Error reading from named pipe", zap.Error(err))
			}
			return
		}
		if len(buf) == 0 {
			continue
		}

		req := pmetricotlp.NewExportRequest()
		if err := req.UnmarshalProto(buf); err != nil {
			r.telemetrySettings.Logger.Error("Failed to unmarshal metrics from named pipe", zap.Error(err))
			continue
		}
		metrics := req.Metrics()

		if err := r.next.ConsumeMetrics(ctx, metrics); err != nil {
			r.telemetrySettings.Logger.Error("Failed to consume metrics", zap.Error(err))
		}
	}
}
