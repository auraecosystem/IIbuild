// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package monitoring

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc/stats"
)

// PeerMaxConcurrentStreams is the per-conn HTTP/2 stream cap RBE
// advertises in its SETTINGS frame. Constant because gRPC-Go does not
// expose the value via public APIs.
const PeerMaxConcurrentStreams int64 = 100

// Populated by SetupViews. Recording into a nil instrument is a
// no-op so the stats handler is safe to invoke before init.
var (
	bsMaxActiveStreams metric.Int64ObservableGauge
	bsPeerMax          metric.Int64ObservableGauge

	bsTTFB         metric.Float64Histogram
	bsClientQueue  metric.Float64Histogram
	bsServerSetup  metric.Float64Histogram
	bsServerFetch  metric.Float64Histogram
	bsBodyDownload metric.Float64Histogram
)

// bsHandler is the singleton stats handler. Per-RPC state lives on
// the ctx returned by TagRPC.
var bsHandler = &bytestreamStatsHandler{}

// BytestreamStatsHandler returns the stats.Handler backing the
// bytestream.* metrics. Wire via grpc.WithStatsHandler.
func BytestreamStatsHandler() stats.Handler { return bsHandler }

// connState tracks active streams on one TCP conn, keyed by local
// address (uniquely identifies the conn from this process).
type connState struct {
	active atomic.Int64
}

// bytestreamReadMethod gates stage histograms; recording other REAPI
// RPCs on the shared conn would dilute the bytestream.read.* series.
const bytestreamReadMethod = "/google.bytestream.ByteStream/Read"

// rpcState carries per-RPC stage timestamps, filled in by HandleRPC.
type rpcState struct {
	method    string // FullMethodName captured from RPCTagInfo
	begin     int64  // unix nanos at stats.Begin
	outHeader int64
	inHeader  int64
	inPayload int64
	// localAddr: set at OutHeader, used to decrement perConn at End.
	localAddr atomic.Pointer[string]
}

type rpcStateKey struct{}

type bytestreamStatsHandler struct {
	// perConn maps localAddr -> *connState. Never evicted; bounded by
	// live TCP conns (~hundreds).
	perConn sync.Map
}

func (h *bytestreamStatsHandler) stateFor(addr string) *connState {
	if v, ok := h.perConn.Load(addr); ok {
		return v.(*connState)
	}
	v, _ := h.perConn.LoadOrStore(addr, &connState{})
	return v.(*connState)
}

// MaxActiveStreams is the highest active-stream count across live
// subconns now. Approaching PeerMaxConcurrentStreams means we're about
// to queue inside gRPC's transport.
func (h *bytestreamStatsHandler) MaxActiveStreams() int64 {
	var max int64
	h.perConn.Range(func(_, v any) bool {
		if n := v.(*connState).active.Load(); n > max {
			max = n
		}
		return true
	})
	return max
}

func (h *bytestreamStatsHandler) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	s := &rpcState{}
	if info != nil {
		s.method = info.FullMethodName
	}
	return context.WithValue(ctx, rpcStateKey{}, s)
}

func (h *bytestreamStatsHandler) HandleRPC(ctx context.Context, rs stats.RPCStats) {
	s, ok := ctx.Value(rpcStateKey{}).(*rpcState)
	if !ok {
		return
	}
	now := time.Now().UnixNano()
	switch v := rs.(type) {
	case *stats.Begin:
		atomic.CompareAndSwapInt64(&s.begin, 0, now)
	case *stats.OutHeader:
		atomic.CompareAndSwapInt64(&s.outHeader, 0, now)
		if v.LocalAddr != nil && s.localAddr.Load() == nil {
			addr := v.LocalAddr.String()
			if s.localAddr.CompareAndSwap(nil, &addr) {
				h.stateFor(addr).active.Add(1)
			}
		}
	case *stats.InHeader:
		atomic.CompareAndSwapInt64(&s.inHeader, 0, now)
	case *stats.InPayload:
		atomic.CompareAndSwapInt64(&s.inPayload, 0, now)
	case *stats.End:
		if ap := s.localAddr.Load(); ap != nil {
			h.stateFor(*ap).active.Add(-1)
		}
		// Stages are method-specific; active streams above are
		// method-agnostic because saturation is a conn-level property.
		if s.method == bytestreamReadMethod {
			h.recordStages(ctx, s, now)
		}
	}
}

func (h *bytestreamStatsHandler) recordStages(ctx context.Context, s *rpcState, end int64) {
	begin := atomic.LoadInt64(&s.begin)
	outH := atomic.LoadInt64(&s.outHeader)
	inH := atomic.LoadInt64(&s.inHeader)
	inP := atomic.LoadInt64(&s.inPayload)
	// Skip stages that never fired (aborted RPCs may not reach InHeader/InPayload).
	if begin > 0 && outH > 0 {
		recordMs(ctx, bsClientQueue, outH-begin)
	}
	if outH > 0 && inH > 0 {
		recordMs(ctx, bsServerSetup, inH-outH)
	}
	if inH > 0 && inP > 0 {
		recordMs(ctx, bsServerFetch, inP-inH)
	}
	if inP > 0 && end > inP {
		recordMs(ctx, bsBodyDownload, end-inP)
	}
	// TTFB: begin -> first byte from server.
	if begin > 0 && inP > 0 {
		recordMs(ctx, bsTTFB, inP-begin)
	}
}

func recordMs(ctx context.Context, h metric.Float64Histogram, ns int64) {
	if h == nil {
		return
	}
	// Mirror staticMetricLabels so dashboards filtering on
	// siso_version / os_family pick up these series.
	h.Record(ctx, float64(ns)/1e6, metric.WithAttributes(staticMetricLabels...))
}

func (h *bytestreamStatsHandler) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

func (h *bytestreamStatsHandler) HandleConn(_ context.Context, _ stats.ConnStats) {}

// setupBytestreamMetrics registers OTel instruments. Called from SetupViews.
func setupBytestreamMetrics() error {
	var err error

	bsMaxActiveStreams, err = meter.Int64ObservableGauge(
		"bytestream.subconn.max_active_streams",
		metric.WithDescription("Maximum active HTTP/2 streams across all live subconns. Approaching PeerMaxConcurrentStreams indicates client-side queueing."),
		metric.WithUnit("{stream}"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(bsHandler.MaxActiveStreams(), metric.WithAttributes(staticMetricLabels...))
			return nil
		}),
	)
	if err != nil {
		return err
	}

	bsPeerMax, err = meter.Int64ObservableGauge(
		"bytestream.subconn.peer_max_concurrent_streams",
		metric.WithDescription("The per-conn HTTP/2 stream cap advertised by the remote (RBE) in its SETTINGS frame. Currently a constant."),
		metric.WithUnit("{stream}"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(PeerMaxConcurrentStreams, metric.WithAttributes(staticMetricLabels...))
			return nil
		}),
	)
	if err != nil {
		return err
	}

	bsTTFB, err = meter.Float64Histogram(
		"bytestream.read.ttfb",
		metric.WithDescription("Time to first byte for ByteStream.Read RPCs."),
		metric.WithUnit("ms"),
	)
	if err != nil {
		return err
	}

	bsClientQueue, err = meter.Float64Histogram(
		"bytestream.read.client_queue",
		metric.WithDescription("Time between gRPC RPC begin and HEADERS frame going on the wire. Non-zero values indicate the client-side stream queue (MAX_CONCURRENT_STREAMS reached)."),
		metric.WithUnit("ms"),
	)
	if err != nil {
		return err
	}

	bsServerSetup, err = meter.Float64Histogram(
		"bytestream.read.server_setup",
		metric.WithDescription("Time between HEADERS going on the wire and the server's initial response headers arriving."),
		metric.WithUnit("ms"),
	)
	if err != nil {
		return err
	}

	bsServerFetch, err = meter.Float64Histogram(
		"bytestream.read.server_fetch",
		metric.WithDescription("Time between server's initial response headers and the first DATA frame. Reflects backend blob-fetch latency."),
		metric.WithUnit("ms"),
	)
	if err != nil {
		return err
	}

	bsBodyDownload, err = meter.Float64Histogram(
		"bytestream.read.body_download",
		metric.WithDescription("Time from first DATA frame to RPC end. Reflects body streaming time."),
		metric.WithUnit("ms"),
	)
	if err != nil {
		return err
	}

	return nil
}

// bytestreamHistogramBuckets: fine resolution sub-second, coarse
// into the alarming tail.
var bytestreamHistogramBuckets = []float64{
	1, 5, 10, 25, 50, 100, 200, 500,
	1000, 2000, 5000, 10000, 30000, 60000, 120000,
}
