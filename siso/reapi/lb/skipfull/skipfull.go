// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package skipfull implements a gRPC LB policy "skip_full_rr":
// round_robin restricted to subchannels with active streams below Cap
// (default 80, under the HTTP/2 MAX_CONCURRENT_STREAMS=100 RBE
// advertises). Falls back to plain RR when every sub is at cap.
//
// Plain round_robin keeps piling picks onto saturated subs, turning
// a few held streams into long client-side queue stalls in gRPC's
// stream-wait queue. skip_full_rr removes saturated subs from the
// candidate set so picks only land where they can run.
//
// Enable via serviceConfig:
//
//	{"loadBalancingConfig":[{"skip_full_rr":{}}]}
//
// Importing this package registers the balancer.
package skipfull

import (
	"sync"
	"sync/atomic"

	"google.golang.org/grpc/balancer"
	"google.golang.org/grpc/balancer/base"
)

// Name is the registered balancer name; goes in serviceConfig.
const Name = "skip_full_rr"

// Cap is the per-subconn active-stream threshold. Below
// MAX_CONCURRENT_STREAMS=100 so we steer away before the wall.
var Cap atomic.Int64

func init() {
	Cap.Store(80)
	balancer.Register(base.NewBalancerBuilder(Name, &pickerBuilder{}, base.Config{HealthCheck: true}))
}

type pickerBuilder struct{}

// subState survives picker rebuilds. Pickers are recreated on LB
// state changes; inFlight must NOT reset because outstanding RPCs
// from the old picker still own stream slots.
type subState struct {
	inFlight atomic.Int64
}

// subStates: process-wide registry, never evicted (bounded by
// ClientConn lifetime, entries are small).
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
		stateFor(sc) // pre-create so Pick can't see nil
	}
	return &picker{subs: subs}
}

type picker struct {
	subs []balancer.SubConn
	mu   sync.Mutex
	next uint64
}

// Pick reserves a slot on a sub-Cap subchannel via speculative Add(1)
// + rollback on overshoot, rotating the start position for fairness.
// If every sub is at cap, falls back to plain RR (gRPC's stream-wait
// queue then absorbs new picks, matching round_robin under saturation).
func (p *picker) Pick(_ balancer.PickInfo) (balancer.PickResult, error) {
	cap := Cap.Load()
	n := uint64(len(p.subs))

	p.mu.Lock()
	start := p.next % n
	p.next++
	p.mu.Unlock()

	for i := uint64(0); i < n; i++ {
		sc := p.subs[(start+i)%n]
		state := stateFor(sc)
		if state.inFlight.Add(1) <= cap {
			return balancer.PickResult{
				SubConn: sc,
				Done: func(_ balancer.DoneInfo) {
					state.inFlight.Add(-1)
				},
			}, nil
		}
		state.inFlight.Add(-1)
	}

	// All saturated: commit to rotation position; transport's
	// stream-wait queue holds the RPC until a slot frees.
	sc := p.subs[start]
	state := stateFor(sc)
	state.inFlight.Add(1)
	return balancer.PickResult{
		SubConn: sc,
		Done: func(_ balancer.DoneInfo) {
			state.inFlight.Add(-1)
		},
	}, nil
}
