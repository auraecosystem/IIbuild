// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package skipfull implements a gRPC load-balancing policy named
// "skip_full_rr". It is round_robin restricted to subchannels whose
// per-conn active stream count is below a cap (default 80, leaving
// headroom under the HTTP/2 MAX_CONCURRENT_STREAMS=100 limit RBE
// advertises). If every subchannel is at cap, it falls back to plain
// round_robin so progress isn't blocked.
//
// Why not plain round_robin: when a few server-side stalls hold open
// streams on one TCP connection, round_robin keeps sending new picks
// to that connection until its 100-stream cap is reached. New picks
// past the cap wait inside gRPC's stream-wait queue until an existing
// stream completes. The result is that one slow server response turns
// into many long client-side queue stalls on the same connection.
// skip_full_rr removes saturated subchannels from the candidate set,
// so each subchannel only carries streams it can actually drive.
//
// Why not latency-aware scoring (EWMA over observed RPC latency):
// per-(server, connection) latency variation is small once saturated
// connections are avoided, so the EWMA term mostly adds noise rather
// than improving picks. Keeping the policy simple also means no
// shared state, no ejection bookkeeping, and no convergence time.
//
// Selection: include in gRPC serviceConfig as
//
//	{"loadBalancingConfig":[{"skip_full_rr":{}}]}
//
// Importing this package is enough to register the balancer.
package skipfull

import (
	"sync"
	"sync/atomic"

	"google.golang.org/grpc/balancer"
	"google.golang.org/grpc/balancer/base"
)

// Name is the registered balancer name; goes in serviceConfig.
const Name = "skip_full_rr"

// Cap is the per-subconn active-stream threshold above which a
// subchannel is excluded from picks. Below the HTTP/2 default of
// MAX_CONCURRENT_STREAMS=100 so we don't have to wait until the wall
// to steer away. Exposed for tests / tuning.
var Cap atomic.Int64

func init() {
	Cap.Store(80)
	balancer.Register(base.NewBalancerBuilder(Name, &pickerBuilder{}, base.Config{HealthCheck: true}))
}

type pickerBuilder struct{}

// subState carries one atomic counter per SubConn that survives
// picker rebuilds. Picker objects are recreated whenever the LB
// observes a state change; the inFlight counter must NOT reset on
// rebuild because outstanding RPCs from the old picker still own
// stream slots.
type subState struct {
	inFlight atomic.Int64
}

// subStates is a process-wide registry keyed by SubConn. We never
// evict; that's OK because SubConn lifecycle is bounded by the
// ClientConn's lifetime, and the entries are small.
var subStates sync.Map // map[balancer.SubConn]*subState

func stateFor(sc balancer.SubConn) *subState {
	if v, ok := subStates.Load(sc); ok {
		return v.(*subState)
	}
	v, _ := subStates.LoadOrStore(sc, &subState{})
	return v.(*subState)
}

func (*pickerBuilder) Build(info base.PickerBuildInfo) balancer.Picker {
	if len(info.ReadySCs) == 0 {
		return base.NewErrPicker(balancer.ErrNoSubConnAvailable)
	}
	subs := make([]balancer.SubConn, 0, len(info.ReadySCs))
	for sc := range info.ReadySCs {
		subs = append(subs, sc)
		// Pre-create the state entry so Pick doesn't see nil on
		// first request.
		stateFor(sc)
	}
	return &picker{subs: subs}
}

type picker struct {
	subs []balancer.SubConn
	mu   sync.Mutex
	next uint64
}

// Pick filters to subconns with active stream count below Cap and
// round-robins among the survivors. If everything is at cap, falls
// back to plain RR over all subs so we don't return an error: the
// underlying gRPC transport will queue inside its own stream-wait
// queue, which is the same behavior as plain round_robin under full
// saturation and no worse.
func (p *picker) Pick(_ balancer.PickInfo) (balancer.PickResult, error) {
	cap := Cap.Load()
	available := make([]balancer.SubConn, 0, len(p.subs))
	for _, sc := range p.subs {
		if stateFor(sc).inFlight.Load() < cap {
			available = append(available, sc)
		}
	}
	if len(available) == 0 {
		available = p.subs
	}

	p.mu.Lock()
	idx := p.next % uint64(len(available))
	p.next++
	p.mu.Unlock()
	sc := available[idx]

	state := stateFor(sc)
	state.inFlight.Add(1)
	return balancer.PickResult{
		SubConn: sc,
		Done: func(_ balancer.DoneInfo) {
			state.inFlight.Add(-1)
		},
	}, nil
}
