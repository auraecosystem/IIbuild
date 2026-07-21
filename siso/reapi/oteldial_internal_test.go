// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package reapi

import (
	"net"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
)

// TestOTelDialOptionRecordsMetrics checks that the OpenTelemetry dial option
// records grpc client metrics, not just traces. Dial disables gtransport's
// default telemetry handler when tracing is on, so if this option does not
// record metrics, traced builds record none at all.
func TestOTelDialOptionRecordsMetrics(t *testing.T) {
	ctx := t.Context()
	lis, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	conn, err := grpc.NewClient(lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		otelDialOption(tracenoop.NewTracerProvider(), mp))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// The server has no registered services, so the RPC fails with
	// Unimplemented. The call still records client metrics.
	_ = conn.Invoke(ctx, "/build.bazel.remote.execution.v2.ActionCache/GetActionResult",
		&rpb.GetActionResultRequest{}, &rpb.ActionResult{})

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	var names []string
	found := false
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			names = append(names, m.Name)
			if m.Name == "grpc.client.call.duration" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("recorded metrics = %q, want grpc.client.call.duration among them", names)
	}
}
