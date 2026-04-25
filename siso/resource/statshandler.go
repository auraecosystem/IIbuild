// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resource

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc/stats"
)

// StatsHandler is a grpc/stats.Handler that feeds a Network gate
// with two signals per admitted download RPC:
//
//   - Time to first byte: Begin -> first InPayload. Measured to
//     InPayload rather than InHeader so a server that returns
//     headers fast but stalls on the body does not look healthy.
//   - Wire-level goodput: sum of InPayload.WireLength per window,
//     used as the NIC-saturation signal.
//
// Only RPCs whose method name matches one of the download method
// suffixes contribute samples; control-plane calls are excluded.
type StatsHandler struct {
	g       *Network
	methods []string
}

// NewStatsHandler filters to the ByteStream.Read and BatchReadBlobs
// methods by default.
func NewStatsHandler(g *Network) *StatsHandler {
	return &StatsHandler{
		g: g,
		methods: []string{
			"/google.bytestream.ByteStream/Read",
			"/build.bazel.remote.execution.v2.ContentAddressableStorage/BatchReadBlobs",
		},
	}
}

type rpcStateKey struct{}

type rpcState struct {
	method       string
	begin        time.Time
	firstPayload bool
	include      bool
}

func (h *StatsHandler) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	include := false
	for _, m := range h.methods {
		if strings.HasSuffix(info.FullMethodName, m) || info.FullMethodName == m {
			include = true
			break
		}
	}
	return context.WithValue(ctx, rpcStateKey{}, &rpcState{
		method:  info.FullMethodName,
		include: include,
	})
}

func (h *StatsHandler) HandleRPC(ctx context.Context, rs stats.RPCStats) {
	state, _ := ctx.Value(rpcStateKey{}).(*rpcState)
	if state == nil || !state.include {
		return
	}
	switch ev := rs.(type) {
	case *stats.Begin:
		state.begin = ev.BeginTime
	case *stats.InPayload:
		if !state.firstPayload {
			state.firstPayload = true
			if !state.begin.IsZero() {
				h.g.observeTTFB(ev.RecvTime.Sub(state.begin))
			}
		}
		if ev.WireLength > 0 {
			h.g.observeWireBytes(int64(ev.WireLength))
		}
	}
}

func (h *StatsHandler) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

func (h *StatsHandler) HandleConn(context.Context, stats.ConnStats) {}

// ChainStatsHandlers returns a single stats.Handler that dispatches
// every event to each handler in order. Useful when grpc's single
// WithStatsHandler slot has to serve both telemetry (rpcstats) and
// admission (resource.StatsHandler).
func ChainStatsHandlers(handlers ...stats.Handler) stats.Handler {
	return chainedHandler(handlers)
}

type chainedHandler []stats.Handler

func (c chainedHandler) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	for _, h := range c {
		ctx = h.TagRPC(ctx, info)
	}
	return ctx
}

func (c chainedHandler) HandleRPC(ctx context.Context, rs stats.RPCStats) {
	for _, h := range c {
		h.HandleRPC(ctx, rs)
	}
}

func (c chainedHandler) TagConn(ctx context.Context, info *stats.ConnTagInfo) context.Context {
	for _, h := range c {
		ctx = h.TagConn(ctx, info)
	}
	return ctx
}

func (c chainedHandler) HandleConn(ctx context.Context, cs stats.ConnStats) {
	for _, h := range c {
		h.HandleConn(ctx, cs)
	}
}

// AddPeerEvent forwards to the first chained handler that implements
// it. Preserves reapi/cas.go's type-switch contract for recording
// watchdog fires into rpcstats.
func (c chainedHandler) AddPeerEvent(ctx context.Context, name string, delta int64) {
	for _, h := range c {
		if pe, ok := h.(interface {
			AddPeerEvent(context.Context, string, int64)
		}); ok {
			pe.AddPeerEvent(ctx, name, delta)
			return
		}
	}
}

// AddEvent forwards to the first chained handler that implements it.
func (c chainedHandler) AddEvent(name string, delta int64) {
	for _, h := range c {
		if e, ok := h.(interface{ AddEvent(string, int64) }); ok {
			e.AddEvent(name, delta)
			return
		}
	}
}
