// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package latencylb

import (
	"math"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/balancer"
)

// fakeSubConn is a minimal balancer.SubConn that satisfies the
// interface purely by embedding it. Tests only use it as a map key
// and slice element, so the embedded nil interface is never
// dereferenced.
type fakeSubConn struct{ balancer.SubConn }

// newPicker returns a picker populated with n fresh peers, sharing
// its pickerBuilder's peers map so both views agree. Use
// p.pb.aimdEnabled = true to flip AIMD on for a test.
func newPicker(n int) *picker {
	pb := &pickerBuilder{peers: make(map[balancer.SubConn]*peerState, n)}
	p := &picker{pb: pb, peers: pb.peers}
	for i := 0; i < n; i++ {
		sc := &fakeSubConn{}
		pb.peers[sc] = &peerState{}
		p.scs = append(p.scs, sc)
	}
	return p
}

func TestCanEjectOne(t *testing.T) {
	tests := []struct {
		name     string
		total    int
		ejected  int
		want     bool
	}{
		// Small fleets hit the min-live floor.
		{"empty fleet", 0, 0, false},
		{"single peer", 1, 0, false},
		{"two peers, none ejected", 2, 0, false},

		// 3 peers: 40% caps at 1 ejected (0.4 * 3 = 1.2).
		{"three peers, none ejected", 3, 0, true},
		{"three peers, one ejected", 3, 1, false},

		// 5 peers: 40% caps at 2 ejected.
		{"five peers, none ejected", 5, 0, true},
		{"five peers, one ejected", 5, 1, true},
		{"five peers, two ejected", 5, 2, false},

		// 8 peers: 40% caps at 3 ejected.
		{"eight peers, none ejected", 8, 0, true},
		{"eight peers, two ejected", 8, 2, true},
		{"eight peers, three ejected", 8, 3, false},

		// 10 peers: 40% caps at 4 ejected.
		{"ten peers, three ejected", 10, 3, true},
		{"ten peers, four ejected", 10, 4, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := canEjectOne(tt.total, tt.ejected)
			if got != tt.want {
				t.Errorf("canEjectOne(total=%d, ejected=%d) = %v, want %v",
					tt.total, tt.ejected, got, tt.want)
			}
		})
	}
}

// TestPicker_CanEjectAnother_Floor drives canEjectAnother against a
// live picker, ejecting peers one at a time until the guard trips,
// to confirm the wrapper correctly counts ejected peers and enforces
// the minLivePeers floor beyond what canEjectOne's pure-math tests
// prove.
func TestPicker_CanEjectAnother_Floor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 5 // 40% cap allows 2 ejections before blocking.
		p := newPicker(n)

		if !p.canEjectAnother() {
			t.Fatal("fresh fleet of 5: first ejection should be allowed")
		}
		p.peers[p.scs[0]].eject()

		if !p.canEjectAnother() {
			t.Fatal("one ejected of 5: second ejection should be allowed")
		}
		p.peers[p.scs[1]].eject()

		if p.canEjectAnother() {
			t.Error("two ejected of 5: third ejection would exceed 40% cap")
		}
	})
}

// TestPeerState_EjectLifecycle walks a peer through ejection,
// cooldown, probation, and back to normal using synctest's virtual
// clock. Each phase transition is asserted at its exact deadline.
func TestPeerState_EjectLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := &peerState{}

		// Before any eject, the peer is neither ejected nor probating.
		if ps.isEjected() {
			t.Fatal("fresh peer reports ejected")
		}
		if ps.isOnProbation() {
			t.Fatal("fresh peer reports on probation")
		}

		ps.eject()

		// Immediately after eject: cooldown active, probation inactive
		// (isOnProbation returns false while still ejected so callers
		// do not double-penalize).
		if !ps.isEjected() {
			t.Fatal("peer not ejected immediately after eject()")
		}
		if ps.isOnProbation() {
			t.Fatal("peer reports probation during the cooldown window")
		}
		if got := ps.ejections.Load(); got != 1 {
			t.Fatalf("ejections counter = %d, want 1", got)
		}

		// Advance to just before cooldown ends: still ejected.
		time.Sleep(ejectionCooldown - time.Nanosecond)
		if !ps.isEjected() {
			t.Fatal("peer rejoined early, before cooldown expired")
		}

		// Cooldown expires: peer is re-admitted but enters probation.
		time.Sleep(time.Nanosecond)
		if ps.isEjected() {
			t.Fatal("peer still ejected after ejectionCooldown")
		}
		if !ps.isOnProbation() {
			t.Fatal("peer not on probation immediately after cooldown")
		}

		// Advance to the probation deadline: still on probation up to,
		// but not including, the deadline.
		time.Sleep(probationDuration - time.Nanosecond)
		if !ps.isOnProbation() {
			t.Fatal("peer left probation early")
		}

		// Past the deadline: normal again.
		time.Sleep(time.Nanosecond)
		if ps.isOnProbation() {
			t.Fatal("peer still on probation after probationDuration")
		}
		if ps.isEjected() {
			t.Fatal("peer unexpectedly ejected after probation")
		}
	})
}

// TestPeerState_EjectIdempotentInCooldown asserts a second eject()
// while the peer is still in cooldown is a no-op: same deadlines,
// same counter.
func TestPeerState_EjectIdempotentInCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := &peerState{}

		ps.eject()
		until1 := ps.ejectedUntilUnixNano.Load()
		probUntil1 := ps.probationUntilUnixNano.Load()
		if got := ps.ejections.Load(); got != 1 {
			t.Fatalf("first eject: ejections = %d, want 1", got)
		}

		// Advance partway through the cooldown. If eject() were
		// unguarded, a second call would move the deadline forward by
		// the elapsed amount.
		time.Sleep(ejectionCooldown / 2)

		ps.eject()
		if got := ps.ejectedUntilUnixNano.Load(); got != until1 {
			t.Errorf("second eject shifted ejectedUntil: %d -> %d", until1, got)
		}
		if got := ps.probationUntilUnixNano.Load(); got != probUntil1 {
			t.Errorf("second eject shifted probationUntil: %d -> %d", probUntil1, got)
		}
		if got := ps.ejections.Load(); got != 1 {
			t.Errorf("second eject bumped counter: ejections = %d, want 1", got)
		}
	})
}

// TestPeerState_EjectConcurrent fires eject() from many goroutines
// in parallel on a fresh peer and asserts exactly one wins the CAS.
func TestPeerState_EjectConcurrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := &peerState{}
		const n = 50

		var wg sync.WaitGroup
		start := make(chan struct{})
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				ps.eject()
			}()
		}
		close(start)
		wg.Wait()

		if got := ps.ejections.Load(); got != 1 {
			t.Errorf("concurrent eject x%d: ejections = %d, want exactly 1", n, got)
		}
		if !ps.isEjected() {
			t.Error("peer not ejected after concurrent eject() calls")
		}
	})
}

// TestPeerState_EjectResets verifies that a second eject() during a
// probation window restarts the full cooldown+probation cycle from
// "now" rather than extending the existing one.
func TestPeerState_EjectResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := &peerState{}
		ps.eject()
		// Land inside the probation window.
		time.Sleep(ejectionCooldown + probationDuration/2)
		if !ps.isOnProbation() {
			t.Fatal("setup: peer not on probation at mid-probation")
		}

		ps.eject()
		if !ps.isEjected() {
			t.Fatal("second eject did not re-enter the cooldown window")
		}

		// Old probation deadline would have been at T = cooldown +
		// probation relative to the first eject; by now that is in the
		// past, so if the second eject had done nothing the peer would
		// report normal. Instead it must be ejected for a fresh
		// cooldown.
		time.Sleep(ejectionCooldown - time.Nanosecond)
		if !ps.isEjected() {
			t.Fatal("second eject's cooldown shorter than expected")
		}
	})
}

// TestPicker_Score_ProbationPenalty checks that a probating peer's
// score is inflated by probationPenalty, relative to the same peer
// with the same EWMA after probation expires.
func TestPicker_Score_ProbationPenalty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := newPeerStateWithEwma(t, 100*time.Millisecond, coldStartSamples+1)
		p := &picker{coldStartEwma: defaultColdEwma}

		baseline := p.score(ps)

		ps.eject()
		time.Sleep(ejectionCooldown) // enter probation
		if !ps.isOnProbation() {
			t.Fatal("setup: peer not on probation")
		}

		penalised := p.score(ps)
		want := baseline * probationPenalty
		if !approxEqual(penalised, want) {
			t.Errorf("probation score = %v, want %v (baseline %v * %.2fx)",
				penalised, want, baseline, probationPenalty)
		}

		// After probation, score returns to baseline.
		time.Sleep(probationDuration)
		if ps.isOnProbation() {
			t.Fatal("peer still on probation after duration expired")
		}
		if got := p.score(ps); !approxEqual(got, baseline) {
			t.Errorf("post-probation score = %v, want %v", got, baseline)
		}
	})
}

// newPeerStateWithEwma returns a peer whose EWMA and sample counter
// have been primed by replaying observe(). The actual observe()
// algorithm seeds the EWMA directly during cold start, so calling
// it samples times is equivalent to having that many identical
// observations.
func newPeerStateWithEwma(t *testing.T, ewma time.Duration, samples int32) *peerState {
	t.Helper()
	ps := &peerState{}
	for i := int32(0); i < samples; i++ {
		ps.observe(ewma)
	}
	return ps
}

// TestPicker_Score_Ordering asserts the P2C comparator picks the
// expected winner across representative peer-state pairings.
func TestPicker_Score_Ordering(t *testing.T) {
	const coldStart = 100 * time.Millisecond
	tests := []struct {
		name   string
		winner peerSpec
		loser  peerSpec
	}{
		{
			name:   "both past cold start, lower EWMA wins",
			winner: peerSpec{samples: coldStartSamples + 1, ewma: 1 * time.Second},
			loser:  peerSpec{samples: coldStartSamples + 1, ewma: 3 * time.Second},
		},
		{
			name:   "past-CS fast beats partial-samples slow",
			winner: peerSpec{samples: coldStartSamples + 1, ewma: 1500 * time.Millisecond},
			loser:  peerSpec{samples: 2, ewma: 3 * time.Second},
		},
		{
			// Fresh peer scores at coldStartEwma so it gets its
			// first probe; the only case where measured-fast loses.
			name:   "fresh (0-sample) peer wins over any measured peer",
			winner: peerSpec{samples: 0},
			loser:  peerSpec{samples: 10, ewma: 500 * time.Millisecond},
		},
		{
			name:   "1-sample fast beats 1-sample slow",
			winner: peerSpec{samples: 1, ewma: 1 * time.Second},
			loser:  peerSpec{samples: 1, ewma: 4 * time.Second},
		},
		{
			name:   "same EWMA, fewer in-flight wins",
			winner: peerSpec{samples: 10, ewma: 1 * time.Second, inFlight: 2},
			loser:  peerSpec{samples: 10, ewma: 1 * time.Second, inFlight: 20},
		},
		{
			name:   "probation peer loses the tiebreaker",
			winner: peerSpec{samples: 10, ewma: 1 * time.Second},
			loser:  peerSpec{samples: 10, ewma: 1 * time.Second, onProbation: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &picker{coldStartEwma: coldStart}
				w := makePeer(t, tt.winner)
				l := makePeer(t, tt.loser)
				sw := p.score(w)
				sl := p.score(l)
				if !(sw < sl) {
					t.Errorf("winner did not produce smaller score: "+
						"score(winner)=%v, score(loser)=%v", sw, sl)
				}
			})
		})
	}
}

// peerSpec is a compact description of a peer state used to
// construct test peers for Score_Ordering pairings.
type peerSpec struct {
	samples     int32
	ewma        time.Duration
	inFlight    int64
	onProbation bool
}

// makePeer returns a peerState primed to spec. Must be called inside
// a synctest.Test bubble whenever onProbation is true because eject
// uses time.Now.
func makePeer(t *testing.T, s peerSpec) *peerState {
	t.Helper()
	ps := &peerState{}
	for i := int32(0); i < s.samples; i++ {
		ps.observe(s.ewma)
	}
	if s.inFlight > 0 {
		ps.inFlight.Add(s.inFlight)
	}
	if s.onProbation {
		ps.eject()
		time.Sleep(ejectionCooldown)
		if !ps.isOnProbation() {
			t.Fatalf("setup: peer did not enter probation")
		}
	}
	return ps
}

// approxEqual tolerates the float-rounding that creeps in when EWMA
// math composes with the probation multiplier. 1e-9 relative error is
// far below anything observable from RPC latency.
func approxEqual(a, b float64) bool {
	diff := a - b
	if diff < 0 {
		diff = -diff
	}
	scale := b
	if scale < 0 {
		scale = -scale
	}
	if scale == 0 {
		return diff < 1e-9
	}
	return diff/scale < 1e-9
}

// newPeerStateWithBaseline returns a peer whose baseline has been
// seeded to b and whose slow-start flag is in the given state. Tests
// use this to exercise adjustLimit without running through observe().
func newPeerStateWithBaseline(b time.Duration, slowStartDone bool) *peerState {
	ps := &peerState{}
	ps.baselineBits.Store(math.Float64bits(float64(b)))
	ps.slowStartDone.Store(slowStartDone)
	return ps
}

// TestAdjustLimit_SlowStartDoubles asserts that while the peer has
// never shrunk, each grow tick doubles L rather than adding +1/L.
func TestAdjustLimit_SlowStartDoubles(t *testing.T) {
	baseline := 100 * time.Millisecond
	fast := baseline + aimdAlpha/2 // queue_delay < aimdAlpha → grow
	ps := newPeerStateWithBaseline(baseline, false /* slow-start active */)

	if ps.loadConcurrencyLimit() != aimdL0 {
		t.Fatalf("seed L = %v, want %v", ps.loadConcurrencyLimit(), aimdL0)
	}
	ps.adjustLimit(fast)
	if got := ps.loadConcurrencyLimit(); !approxEqual(got, aimdL0*2) {
		t.Errorf("after 1 grow tick in slow-start: L = %v, want %v", got, aimdL0*2)
	}
	ps.adjustLimit(fast)
	if got := ps.loadConcurrencyLimit(); !approxEqual(got, aimdL0*4) {
		t.Errorf("after 2 grow ticks: L = %v, want %v", got, aimdL0*4)
	}
	// Driving to saturation should cap at aimdLMax, not overshoot.
	for range 10 {
		ps.adjustLimit(fast)
	}
	if got := ps.loadConcurrencyLimit(); got != aimdLMax {
		t.Errorf("after slow-start saturation: L = %v, want %v", got, aimdLMax)
	}
}

// TestAdjustLimit_AdditiveAfterShrink asserts that once slow-start is
// done the grow tick switches to the +1/L classic-AIMD increment.
func TestAdjustLimit_AdditiveAfterShrink(t *testing.T) {
	baseline := 100 * time.Millisecond
	fast := baseline + aimdAlpha/2
	ps := newPeerStateWithBaseline(baseline, true /* slow-start done */)

	prev := ps.loadConcurrencyLimit()
	ps.adjustLimit(fast)
	want := prev + 1.0/prev
	if got := ps.loadConcurrencyLimit(); !approxEqual(got, want) {
		t.Errorf("first additive grow: L = %v, want %v", got, want)
	}
	// Additive growth from 8 to 64 takes approximately
	// integral(L dL) = (64^2-8^2)/2 = 1984 steps.
	for range 3000 {
		ps.adjustLimit(fast)
	}
	if got := ps.loadConcurrencyLimit(); got != aimdLMax {
		t.Errorf("after additive saturation: L = %v, want %v", got, aimdLMax)
	}
}

// TestAdjustLimit_MultiplicativeShrink asserts slow samples shrink
// L by aimdDecay per tick, bottoming at aimdLMin, and that the first
// shrink flips slowStartDone so subsequent grows are additive.
func TestAdjustLimit_MultiplicativeShrink(t *testing.T) {
	baseline := 100 * time.Millisecond
	slow := baseline + aimdBeta + 100*time.Millisecond // queue_delay > aimdBeta
	ps := newPeerStateWithBaseline(baseline, false)
	ps.concurrencyLimitBits.Store(math.Float64bits(aimdLMax))

	ps.adjustLimit(slow)
	if got := ps.loadConcurrencyLimit(); !approxEqual(got, aimdLMax*aimdDecay) {
		t.Errorf("after first shrink: L = %v, want %v", got, aimdLMax*aimdDecay)
	}
	if !ps.slowStartDone.Load() {
		t.Error("first shrink did not flip slowStartDone")
	}
	for range 200 {
		ps.adjustLimit(slow)
	}
	if got := ps.loadConcurrencyLimit(); got != aimdLMin {
		t.Errorf("after shrink saturation: L = %v, want %v", got, aimdLMin)
	}
}

// TestAdjustLimit_StableBand asserts queue_delay between aimdAlpha
// and aimdBeta leaves L and slowStartDone unchanged.
func TestAdjustLimit_StableBand(t *testing.T) {
	baseline := 100 * time.Millisecond
	mid := baseline + (aimdAlpha+aimdBeta)/2
	ps := newPeerStateWithBaseline(baseline, false)
	before := ps.loadConcurrencyLimit()
	for range 50 {
		ps.adjustLimit(mid)
	}
	if got := ps.loadConcurrencyLimit(); got != before {
		t.Errorf("stable band changed L: %v -> %v", before, got)
	}
	if ps.slowStartDone.Load() {
		t.Error("stable band flipped slowStartDone")
	}
}

// TestAdjustLimit_NoBaselineNoOp asserts that adjustLimit is a no-op
// before observe() has set the baseline, so cold-start picks before
// the first completed RPC do not drive L in either direction.
func TestAdjustLimit_NoBaselineNoOp(t *testing.T) {
	ps := &peerState{}
	before := ps.loadConcurrencyLimit()
	ps.adjustLimit(5 * time.Second)
	if got := ps.loadConcurrencyLimit(); got != before {
		t.Errorf("adjustLimit with no baseline changed L: %v -> %v", before, got)
	}
}

// TestObserve_TracksBaseline asserts that observe() records the
// minimum observed duration and never drifts upward.
func TestObserve_TracksBaseline(t *testing.T) {
	ps := &peerState{}
	if got := ps.loadBaseline(); got != 0 {
		t.Fatalf("fresh peer baseline = %v, want 0", got)
	}
	ps.observe(500 * time.Millisecond)
	if got := ps.loadBaseline(); got != 500*time.Millisecond {
		t.Errorf("baseline after first sample = %v, want 500ms", got)
	}
	// Lower sample updates baseline.
	ps.observe(200 * time.Millisecond)
	if got := ps.loadBaseline(); got != 200*time.Millisecond {
		t.Errorf("baseline after faster sample = %v, want 200ms", got)
	}
	// Higher samples leave baseline unchanged no matter how many.
	for range 100 {
		ps.observe(5 * time.Second)
	}
	if got := ps.loadBaseline(); got != 200*time.Millisecond {
		t.Errorf("baseline drifted under slow samples: %v, want stable 200ms", got)
	}
}

// TestFilterByAIMDCap_ExcludesPeersAtCap asserts peers whose
// inFlight has reached L are removed from the candidate pool and
// their throttleSkips counter is incremented.
func TestFilterByAIMDCap_ExcludesPeersAtCap(t *testing.T) {
	p := newPicker(4)
	// Peers 0 and 1 are at their cap; 2 and 3 have headroom.
	atCap := []int{0, 1}
	for _, i := range atCap {
		ps := p.peers[p.scs[i]]
		ps.concurrencyLimitBits.Store(math.Float64bits(4.0))
		ps.inFlight.Store(4) // inFlight >= L → excluded
	}

	available := p.filterByAIMDCap(p.scs)
	if len(available) != 2 {
		t.Fatalf("available = %d peers, want 2 (the two with headroom)", len(available))
	}
	for _, i := range atCap {
		if got := p.peers[p.scs[i]].throttleSkips.Load(); got != 1 {
			t.Errorf("peer %d throttleSkips = %d, want 1", i, got)
		}
	}
	for i := 2; i < 4; i++ {
		if got := p.peers[p.scs[i]].throttleSkips.Load(); got != 0 {
			t.Errorf("peer %d (headroom) throttleSkips = %d, want 0", i, got)
		}
	}
}

// TestFilterByAIMDCap_FleetSaturatedFallback asserts that when
// every live peer is at cap the filter returns the full live set
// rather than an empty slice, so P2C never stalls on saturation.
func TestFilterByAIMDCap_FleetSaturatedFallback(t *testing.T) {
	p := newPicker(3)
	for _, sc := range p.scs {
		ps := p.peers[sc]
		ps.concurrencyLimitBits.Store(math.Float64bits(2.0))
		ps.inFlight.Store(5) // everyone over cap
	}

	available := p.filterByAIMDCap(p.scs)
	if len(available) != len(p.scs) {
		t.Fatalf("fallback returned %d peers, want full live set of %d",
			len(available), len(p.scs))
	}
	// Every peer's throttleSkips bumped.
	for i, sc := range p.scs {
		if got := p.peers[sc].throttleSkips.Load(); got != 1 {
			t.Errorf("peer %d throttleSkips = %d, want 1", i, got)
		}
	}
}

// TestEject_ResetsConcurrencyLimit confirms eject() restores L to
// aimdL0 and re-enables slow-start, so a peer re-admitted after
// cooldown probes from the seed rather than flooding back at its
// pre-eject cap.
func TestEject_ResetsConcurrencyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := &peerState{}
		// Grow L away from the seed and mark slow-start finished.
		ps.concurrencyLimitBits.Store(math.Float64bits(32.0))
		ps.slowStartDone.Store(true)
		if got := ps.loadConcurrencyLimit(); got != 32.0 {
			t.Fatalf("setup: L = %v, want 32", got)
		}
		ps.eject()
		if got := ps.loadConcurrencyLimit(); got != aimdL0 {
			t.Errorf("post-eject L = %v, want aimdL0 (%v)", got, aimdL0)
		}
		if ps.slowStartDone.Load() {
			t.Error("post-eject slowStartDone = true, want false (re-entered slow-start)")
		}
	})
}
