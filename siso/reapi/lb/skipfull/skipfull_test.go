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

// fakeSubConn satisfies balancer.SubConn for picker tests. We only
// need it to be a unique comparable value; none of the SubConn methods
// are invoked by the picker code path.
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

// Each Pick that returns a SubConn must hand back a Done that drops
// the per-conn active counter; otherwise the picker would drift.
func TestPicker_DoneDecrements(t *testing.T) {
	p, subs := newPickerFor(t, 4)
	for _, sc := range subs {
		res, err := p.Pick(balancer.PickInfo{})
		if err != nil {
			t.Fatalf("Pick: %v", err)
		}
		if stateFor(sc).inFlight.Load() == 0 {
			// not necessarily THIS subconn was picked, but SOMETHING
			// got incremented; we'll verify via aggregate.
		}
		_ = res.SubConn
		res.Done(balancer.DoneInfo{})
	}
	// After every Pick has Done()'d, all counters back to zero.
	for _, sc := range subs {
		if got := stateFor(sc).inFlight.Load(); got != 0 {
			t.Errorf("sub %d: inFlight=%d after Done, want 0", sc.id, got)
		}
	}
}

// When every subconn is at or above Cap, the picker must fall back
// to picking from the full set (rather than returning an error). The
// underlying gRPC transport will queue the new stream itself; we
// don't make things WORSE by erroring out picks.
func TestPicker_FallbackWhenAllSaturated(t *testing.T) {
	p, subs := newPickerFor(t, 3)
	// Pre-load all subs to Cap so none are eligible.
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
	// Reset for other tests.
	for _, sc := range subs {
		stateFor(sc).inFlight.Store(0)
	}
}

// When some subconns are saturated and some aren't, picks land on
// the non-saturated ones exclusively.
func TestPicker_AvoidsSaturated(t *testing.T) {
	p, subs := newPickerFor(t, 5)
	// Saturate the first 3.
	for i := 0; i < 3; i++ {
		stateFor(subs[i]).inFlight.Store(Cap.Load())
	}
	// 100 picks should all land on subs[3] or subs[4].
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
	// Drain.
	for _, r := range results {
		r.Done(balancer.DoneInfo{})
	}
	for i := 0; i < 3; i++ {
		stateFor(subs[i]).inFlight.Store(0)
	}
}

// Concurrent Pick/Done across many goroutines must leave all
// counters at zero (every increment is matched by a decrement).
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
