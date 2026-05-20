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

// PeerMaxConcurrentStreams is the per-conn HTTP/2 stream cap advertised by
// the remote (RBE) in its SETTINGS frame. Captured here as a constant
// because gRPC-Go does not expose the value through its public APIs; we
// observe it indirectly when active_streams_max climbs toward this value.
// Configurable in case RBE changes the advertised limit.
const PeerMaxConcurrentStreams int64 = 100

// bytestream metric instruments. Populated by SetupViews. Recording into
// a nil instrument is a no-op, so the stats handler is safe to invoke
// before monitoring has been initialized (e.g. unit tests).
var (
	bsMaxActiveStreams metric.Int64ObservableGauge
	bsPeerMax          metric.Int64ObservableGauge

	bsTTFB         metric.Float64Histogram
	bsClientQueue  metric.Float64Histogram
	bsServerSetup  metric.Float64Histogram
	bsServerFetch  metric.Float64Histogram
	bsBodyDownload metric.Float64Histogram
)

// bsHandler is the singleton gRPC stats handler that tracks per-conn
// active streams and records per-RPC stage timings to OTel histograms.
// Per-RPC state is carried on the ctx returned by TagRPC.
var bsHandler = &bytestreamStatsHandler{}

// BytestreamStatsHandler returns the gRPC stats.Handler that backs the
// bytestream.* metrics. Wire it via grpc.WithStatsHandler in DialOptions.
//
// The handler is safe to register before SetupViews runs; recording into
// nil OTel instruments is a no-op.
func BytestreamStatsHandler() stats.Handler { return bsHandler }

// connState tracks active streams on a single TCP connection. Keyed by
// the connection's local address ("[ip]:port") which uniquely identifies
// the TCP conn from this process.
type connState struct {
	active atomic.Int64
}

// rpcState carries per-RPC timestamps that get filled in by HandleRPC as
// the RPC progresses through gRPC's lifecycle events. Stored on the ctx
// returned by TagRPC; the same ctx is delivered to every later HandleRPC
// call for that RPC.
type rpcState struct {
	begin     int64 // unix nanos when stats.Begin fired
	outHeader int64
	inHeader  int64
	inPayload int64
	// localAddr is set when stats.OutHeader fires; used to decrement
	// the per-conn active counter on End.
	localAddr atomic.Pointer[string]
}

type rpcStateKey struct{}

type bytestreamStatsHandler struct {
	// perConn maps localAddr → *connState. sync.Map for lock-free
	// reads in the hot path; entries are never evicted because the
	// keyspace is bounded by the live TCP conns (a few hundred).
	perConn sync.Map
}

func (h *bytestreamStatsHandler) stateFor(addr string) *connState {
	if v, ok := h.perConn.Load(addr); ok {
		return v.(*connState)
	}
	v, _ := h.perConn.LoadOrStore(addr, &connState{})
	return v.(*connState)
}

// MaxActiveStreams returns the highest active-stream count observed
// across all live subconns right now. This is the headroom indicator:
// values approaching PeerMaxConcurrentStreams mean we're about to
// queue inside gRPC's transport.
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

// TagRPC attaches an rpcState slot to the ctx; later HandleRPC events
// for this RPC will see the same slot and fill in timestamps as they
// fire.
func (h *bytestreamStatsHandler) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return context.WithValue(ctx, rpcStateKey{}, &rpcState{})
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
		// Decrement the per-conn active counter, if OutHeader fired.
		if ap := s.localAddr.Load(); ap != nil {
			h.stateFor(*ap).active.Add(-1)
		}
		h.recordStages(ctx, s, now)
	}
}

func (h *bytestreamStatsHandler) recordStages(ctx context.Context, s *rpcState, end int64) {
	begin := atomic.LoadInt64(&s.begin)
	outH := atomic.LoadInt64(&s.outHeader)
	inH := atomic.LoadInt64(&s.inHeader)
	inP := atomic.LoadInt64(&s.inPayload)
	// Only record if the stage actually fired; an aborted RPC may
	// never reach InHeader/InPayload, in which case we don't have a
	// meaningful duration for the later stages.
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
	// TTFB from the caller's perspective is begin → first byte.
	if begin > 0 && inP > 0 {
		recordMs(ctx, bsTTFB, inP-begin)
	}
}

func recordMs(ctx context.Context, h metric.Float64Histogram, ns int64) {
	if h == nil {
		return
	}
	h.Record(ctx, float64(ns)/1e6)
}

func (h *bytestreamStatsHandler) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

func (h *bytestreamStatsHandler) HandleConn(_ context.Context, _ stats.ConnStats) {}

// setupBytestreamMetrics registers the OTel instruments for bytestream
// metrics. Called from SetupViews. Returns the bucket boundaries to
// register in the views block.
func setupBytestreamMetrics() error {
	var err error

	// Active streams gauge: ObservableGauge, OTel polls the callback.
	bsMaxActiveStreams, err = meter.Int64ObservableGauge(
		"bytestream.subconn.max_active_streams",
		metric.WithDescription("Maximum active HTTP/2 streams across all live subconns. Approaching PeerMaxConcurrentStreams indicates client-side queueing."),
		metric.WithUnit("{stream}"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(bsHandler.MaxActiveStreams())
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
			o.Observe(PeerMaxConcurrentStreams)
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

// bytestreamHistogramBuckets is the bucket boundary set we register for
// all bytestream.*.ms histograms. Boundaries are spaced so the healthy
// region (sub-second) gets fine resolution and the alarming tail (tens
// of seconds) is still distinguishable.
var bytestreamHistogramBuckets = []float64{
	1, 5, 10, 25, 50, 100, 200, 500,
	1000, 2000, 5000, 10000, 30000, 60000, 120000,
}
