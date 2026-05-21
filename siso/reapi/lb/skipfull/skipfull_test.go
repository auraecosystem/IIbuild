// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package skipfull

import (
	"sync"
	"testing"

	"google.golang.org/grpc/balancer"
	"google.golang.org/grpc/balancer/base"
	"google.golang.org/grpc/resolver"
)

// fakeSubConn: unique comparable value; SubConn methods unused.
type fakeSubConn struct {
	id int
	balancer.SubConn
}

func (f *fakeSubConn) Connect()                   {}
func (f *fakeSubConn) Shutdown()                  {}
func (f *fakeSubConn) String() string             { return "" }
func (f *fakeSubConn) GetOrBuildProducer(_ balancer.ProducerBuilder) (p balancer.Producer, close func()) {
	return nil, nil
}

func newPickerFor(t *testing.T, n int) (*picker, []*fakeSubConn) {
	t.Helper()
	subs := make([]*fakeSubConn, n)
	ready := make(map[balancer.SubConn]base.SubConnInfo, n)
	for i := range subs {
		subs[i] = &fakeSubConn{id: i}
		ready[subs[i]] = base.SubConnInfo{Address: resolver.Address{}}
	}
	p := (&pickerBuilder{}).Build(base.PickerBuildInfo{ReadySCs: ready}).(*picker)
	return p, subs
}

// Done must decrement; otherwise the picker drifts.
func TestPicker_DoneDecrements(t *testing.T) {
	p, subs := newPickerFor(t, 4)
	for range subs {
		res, err := p.Pick(balancer.PickInfo{})
		if err != nil {
			t.Fatalf("Pick: %v", err)
		}
		res.Done(balancer.DoneInfo{})
	}
	for _, sc := range subs {
		if got := stateFor(sc).inFlight.Load(); got != 0 {
			t.Errorf("sub %d: inFlight=%d after Done, want 0", sc.id, got)
		}
	}
}

// All-saturated falls back rather than errors; gRPC's stream-wait
// queue then absorbs the new picks.
func TestPicker_FallbackWhenAllSaturated(t *testing.T) {
	p, subs := newPickerFor(t, 3)
	for _, sc := range subs {
		stateFor(sc).inFlight.Store(Cap.Load())
	}
	res, err := p.Pick(balancer.PickInfo{})
	if err != nil {
		t.Fatalf("Pick on all-saturated returned error %v; want fallback success", err)
	}
	if res.SubConn == nil {
		t.Fatal("Pick on all-saturated returned nil SubConn")
	}
	res.Done(balancer.DoneInfo{})
	for _, sc := range subs {
		stateFor(sc).inFlight.Store(0)
	}
}

// Mixed saturation: picks land only on non-saturated subs.
func TestPicker_AvoidsSaturated(t *testing.T) {
	p, subs := newPickerFor(t, 5)
	for i := 0; i < 3; i++ {
		stateFor(subs[i]).inFlight.Store(Cap.Load())
	}
	picked := make(map[*fakeSubConn]int)
	results := make([]balancer.PickResult, 0, 100)
	for i := 0; i < 100; i++ {
		res, err := p.Pick(balancer.PickInfo{})
		if err != nil {
			t.Fatalf("Pick: %v", err)
		}
		picked[res.SubConn.(*fakeSubConn)]++
		results = append(results, res)
	}
	for i := 0; i < 3; i++ {
		if picked[subs[i]] > 0 {
			t.Errorf("saturated sub %d got %d picks; want 0", i, picked[subs[i]])
		}
	}
	if picked[subs[3]]+picked[subs[4]] != 100 {
		t.Errorf("non-saturated subs got %d+%d picks; want 100",
			picked[subs[3]], picked[subs[4]])
	}
	for _, r := range results {
		r.Done(balancer.DoneInfo{})
	}
	for i := 0; i < 3; i++ {
		stateFor(subs[i]).inFlight.Store(0)
	}
}

// Speculative Add(1) reservation must enforce Cap strictly under
// concurrent racers; naive Load+later-Add loses this guarantee.
func TestPicker_ConcurrentReservationRespectsCap(t *testing.T) {
	const subs = 4
	p, scs := newPickerFor(t, subs)
	cap := Cap.Load()
	// Park every sub one slot short of cap.
	for _, sc := range scs {
		stateFor(sc).inFlight.Store(cap - 1)
	}

	const goroutines = 200
	var wg sync.WaitGroup
	wg.Add(goroutines)
	results := make([]balancer.PickResult, goroutines)
	for g := 0; g < goroutines; g++ {
		go func(idx int) {
			defer wg.Done()
			res, err := p.Pick(balancer.PickInfo{})
			if err != nil {
				t.Errorf("Pick: %v", err)
				return
			}
			results[idx] = res
		}(g)
	}
	wg.Wait()

	// Post-condition: total inFlight = (cap-1)*subs + goroutines
	// (one bump per Pick, fast-path or fallback).
	var total int64
	for _, sc := range scs {
		total += stateFor(sc).inFlight.Load()
	}
	want := (cap-1)*int64(subs) + int64(goroutines)
	if total != want {
		t.Errorf("total inFlight = %d, want %d (cap-1 per sub + one bump per Pick)", total, want)
	}

	for _, r := range results {
		if r.SubConn != nil {
			r.Done(balancer.DoneInfo{})
		}
	}
	for _, sc := range scs {
		stateFor(sc).inFlight.Store(0)
	}
}

// subState must survive picker rebuilds. The LB recreates pickers on
// state changes, but outstanding RPCs from the old picker still hold
// stream slots on the same SubConn; resetting inFlight here would let
// concurrent picks oversubscribe the conn until the old RPCs finish.
func TestSubStatePersistsAcrossPickerRebuilds(t *testing.T) {
	sub := &fakeSubConn{id: 99}
	ready := map[balancer.SubConn]base.SubConnInfo{sub: {Address: resolver.Address{}}}
	pa := (&pickerBuilder{}).Build(base.PickerBuildInfo{ReadySCs: ready}).(*picker)

	res, err := pa.Pick(balancer.PickInfo{})
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if got := stateFor(sub).inFlight.Load(); got != 1 {
		t.Fatalf("inFlight after Pick = %d, want 1", got)
	}

	// LB rebuilds the picker over the same SubConn set.
	_ = (&pickerBuilder{}).Build(base.PickerBuildInfo{ReadySCs: ready})
	if got := stateFor(sub).inFlight.Load(); got != 1 {
		t.Errorf("inFlight after picker rebuild = %d, want 1 (must NOT reset)", got)
	}

	res.Done(balancer.DoneInfo{})
	if got := stateFor(sub).inFlight.Load(); got != 0 {
		t.Errorf("inFlight after Done = %d, want 0", got)
	}
}

// Concurrent Pick/Done must leave counters at zero.
func TestPicker_ConcurrentDoneDrains(t *testing.T) {
	p, subs := newPickerFor(t, 8)
	const goroutines = 50
	const opsPer = 200
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < opsPer; i++ {
				res, err := p.Pick(balancer.PickInfo{})
				if err != nil {
					return
				}
				res.Done(balancer.DoneInfo{})
			}
		}()
	}
	wg.Wait()
	for _, sc := range subs {
		if got := stateFor(sc).inFlight.Load(); got != 0 {
			t.Errorf("sub %d: inFlight=%d after concurrent Pick/Done, want 0", sc.id, got)
		}
	}
}
