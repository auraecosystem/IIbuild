// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build windows

package namedpipereceiver

import (
	"context"
	"fmt"
	"io"
	"net"

	"github.com/Microsoft/go-winio"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"
)

type pipeMetricsReceiver struct {
	path              string
	next              consumer.Metrics
	telemetrySettings component.TelemetrySettings
	listener          net.Listener
	cancelFunc        context.CancelFunc
}

func newMetricsReceiver(cfg *Config, next consumer.Metrics, telemetrySettings component.TelemetrySettings) (receiver.Metrics, error) {
	return &pipeMetricsReceiver{
		path:              cfg.Path,
		next:              next,
		telemetrySettings: telemetrySettings,
	}, nil
}

func (r *pipeMetricsReceiver) Start(ctx context.Context, host component.Host) error {
	ctx, r.cancelFunc = context.WithCancel(ctx)
	// D:P(A;;GA;;;WD) is an SDDL string that grants Generic All access to Everyone.
	listener, err := winio.ListenPipe(r.path, &winio.PipeConfig{
		InputBufferSize:  64 * 1024,
		OutputBufferSize: 128 * 1024,
	})
	if err != nil {
		return fmt.Errorf("failed to start named pipe listener: %w", err)
	}
	r.listener = listener
	go r.listenLoop(ctx)
	return nil
}

func (r *pipeMetricsReceiver) Shutdown(ctx context.Context) error {
	if r.cancelFunc != nil {
		r.cancelFunc()
	}
	if r.listener != nil {
		return r.listener.Close()
	}
	return nil
}

func (r *pipeMetricsReceiver) listenLoop(ctx context.Context) {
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
		go r.handleMetricsConn(ctx, conn)
	}
}

func (r *pipeMetricsReceiver) handleMetricsConn(ctx context.Context, conn net.Conn) {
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

type pipeLogsReceiver struct {
	path              string
	next              consumer.Logs
	telemetrySettings component.TelemetrySettings
	listener          net.Listener
	cancelFunc        context.CancelFunc
}

func newLogsReceiver(cfg *Config, next consumer.Logs, telemetrySettings component.TelemetrySettings) (receiver.Logs, error) {
	return &pipeLogsReceiver{
		path:              cfg.Path,
		next:              next,
		telemetrySettings: telemetrySettings,
	}, nil
}

func (r *pipeLogsReceiver) Start(ctx context.Context, host component.Host) error {
	ctx, r.cancelFunc = context.WithCancel(ctx)
	listener, err := winio.ListenPipe(r.path, nil)
	if err != nil {
		return fmt.Errorf("failed to start named pipe listener: %w", err)
	}
	r.listener = listener
	go r.listenLoop(ctx)
	return nil
}

func (r *pipeLogsReceiver) Shutdown(ctx context.Context) error {
	if r.cancelFunc != nil {
		r.cancelFunc()
	}
	if r.listener != nil {
		return r.listener.Close()
	}
	return nil
}

func (r *pipeLogsReceiver) listenLoop(ctx context.Context) {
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
		go r.handleLogsConn(ctx, conn)
	}
}

func (r *pipeLogsReceiver) handleLogsConn(ctx context.Context, conn net.Conn) {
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

		req := plogotlp.NewExportRequest()
		if err := req.UnmarshalProto(buf); err != nil {
			r.telemetrySettings.Logger.Error("Failed to unmarshal logs from named pipe", zap.Error(err))
			continue
		}
		logs := req.Logs()

		if err := r.next.ConsumeLogs(ctx, logs); err != nil {
			r.telemetrySettings.Logger.Error("Failed to consume logs", zap.Error(err))
		}
	}
}
