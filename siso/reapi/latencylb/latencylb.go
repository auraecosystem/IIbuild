// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package latencylb implements a gRPC load-balancing policy named
// "latency_aware" that picks subchannels using Power of Two Choices
// over (in_flight + 1) * EWMA_latency.
//
// Compared to round_robin, which sends equal traffic to every ready
// subchannel, latency_aware steers traffic away from peers that are
// systematically slow or transiently wedged. From a Japan client the
// IPv6 GFE VIPs are about 2x slower per ByteStream.Read than the IPv4
// VIPs, and round_robin wastes half the build's budget on the slower
// half of the fleet. latency_aware adapts within a handful of samples.
//
// Selection: include in gRPC serviceConfig as
//
//	{"loadBalancingConfig":[{"latency_aware":{}}]}
//
// Importing this package is enough to register the balancer; callers
// may do so via a blank import.
package latencylb

import (
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/balancer"
	"google.golang.org/grpc/balancer/base"
)

// Name is the registered balancer name. Put in serviceConfig.
const Name = "latency_aware"

const (
	// coldStartSamples is the number of completed RPCs a fresh
	// subchannel needs before its recorded EWMA is trusted. Under
	// cold start the subchannel is scored using the fleet median
	// EWMA so it is competitive, not dominant.
	coldStartSamples = 5

	// ewmaAlpha is the weight of the newest sample in the EWMA. With
	// alpha=0.2 the half-life is about 3 samples; the contribution
	// of a sample decays to below 10% after about 10 samples.
	ewmaAlpha = 0.2

	// defaultColdEwma is used when no peer in the fleet has reached
	// coldStartSamples yet. 100ms is arbitrary but safely above the
	// RTT of any realistic peer, so new peers do not dominate.
	defaultColdEwma = 100 * time.Millisecond

	// maxSampleDuration caps a single observation's contribution to
	// the EWMA. Without a cap, a single 10-minute-wedged RPC would
	// dominate the per-peer score for many subsequent samples.
	maxSampleDuration = 30 * time.Second

	// ejectOnErrorThreshold: if an RPC ends in error after at least
	// this long, the peer is ejected for ejectionCooldown. The
	// ByteStream inactivity watchdog cancels wedged streams at 30s,
	// so any error that lived this long represents a real stall.
	ejectOnErrorThreshold = 30 * time.Second

	// slowPeerRatio: a peer whose EWMA exceeds this many times the
	// fleet-median EWMA is ejected for ejectionCooldown. The factor
	// leaves room for normal peer-to-peer variance while catching
	// genuinely bad backends.
	slowPeerRatio = 5.0

	// ejectionCooldown is how long an ejected peer stays out of the
	// pick pool before being re-admitted. A returning peer then enters
	// probation for probationDuration so P2C keeps preferring other
	// peers until the returnee proves itself.
	ejectionCooldown = 30 * time.Second

	// probationDuration extends past ejectionCooldown: during this
	// window the peer is pickable but its score is inflated by
	// probationPenalty, so P2C only picks it if no better candidate is
	// available. This replaces the "peer rejoins at full weight, gets
	// picked immediately, is still bad, re-ejects" ping-pong cycle
	// with a traffic-driven health check: the peer earns its way back
	// into full rotation only if it actually responds fast enough.
	probationDuration = 30 * time.Second

	// probationPenalty is the multiplicative inflation applied to a
	// probationary peer's P2C score. 1.5 is chosen so the penalty
	// pushes even the fastest real peer below a neighbour with the
	// same raw EWMA, but is small enough that a formerly-wedged peer
	// whose latency has recovered can still win a pairing against a
	// saturated fast peer with many RPCs in flight.
	probationPenalty = 1.5

	// Ejection-fraction cap. An additional ejection is only allowed if
	// the resulting ejected fraction stays at or below
	// maxEjectionNumerator / maxEjectionDenominator. Expressed as two
	// ints so the arithmetic is integer.
	maxEjectionNumerator   = 2
	maxEjectionDenominator = 5 // 40%

	// minLivePeers is the absolute floor on live peers, regardless of
	// fleet size. Tiny fleets (1-2 peers) can never eject anyone.
	minLivePeers = 2

	// AIMD per-peer concurrency limiting.
	//
	// Each peer has a floating concurrency cap L that adapts to a
	// TCP-Vegas-style queue-delay signal: queue_delay = dur - baseline,
	// where baseline is this peer's minimum observed duration. If
	// queue_delay is small the peer has headroom and L grows; if
	// queue_delay is large the peer is queueing and L shrinks. The
	// per-peer baseline anchors the signal so a fleet-wide overload
	// cannot neutralize it (which happened when the signal was a ratio
	// against the live fleet median).
	//
	// Growth uses slow-start: L doubles on each grow tick until the
	// first shrink, after which the classic AIMD additive +1/L kicks
	// in. This climbs from the L0 seed to the peer's actual operating
	// point in O(log) samples instead of O(L) samples.
	//
	// P2C filters out peers whose inFlight >= L, pushing traffic
	// toward peers with headroom. If every live peer is at cap the
	// filter falls back to the unfiltered set so the build never
	// stalls on fleet-wide saturation.
	aimdLMin  = 1.0  // Never fully block a peer; always one heartbeat pick.
	aimdLMax  = 64.0 // Ceiling so no single peer can soak the fleet.
	aimdL0    = 8.0  // Seed before slow-start ramps it up.
	aimdDecay = 0.9  // Multiplicative shrink factor.

	// aimdAlpha is the queue-delay threshold below which the peer is
	// considered to have headroom and L grows. Picked above measurement
	// noise (100ms is the smallest histogram bucket in current use)
	// but below any natural server queuing latency.
	aimdAlpha = 50 * time.Millisecond

	// aimdBeta is the queue-delay threshold above which the peer is
	// considered to be queueing and L shrinks. Chosen conservatively
	// so that isolated slow samples (normal peer variance) do not
	// pull L down; only sustained server queueing does.
	aimdBeta = 500 * time.Millisecond
)

// aimdEnabledFlag reads SISO_REAPI_LB_AIMD once at package load.
// Tests can construct pickerBuilder with aimdEnabled set directly
// without touching this var.
var aimdEnabledFlag = os.Getenv("SISO_REAPI_LB_AIMD") == "true"

func init() {
	balancer.Register(&builder{})
}

// builder is the outer balancer.Builder registered with gRPC. Each
// Build call constructs a fresh pickerBuilder so per-ClientConn state
// is isolated.
type builder struct{}

func (*builder) Name() string { return Name }

func (*builder) Build(cc balancer.ClientConn, opts balancer.BuildOptions) balancer.Balancer {
	pb := &pickerBuilder{
		peers:       make(map[balancer.SubConn]*peerState),
		aimdEnabled: aimdEnabledFlag,
	}
	registerPickerBuilder(pb)
	return base.NewBalancerBuilder(Name, pb, base.Config{}).Build(cc, opts)
}

// registry holds all active pickerBuilders so Dump can walk them. We
// never unregister; siso is short-lived and the overhead is trivial.
var (
	registryMu sync.Mutex
	registry   []*pickerBuilder
)

func registerPickerBuilder(pb *pickerBuilder) {
	registryMu.Lock()
	registry = append(registry, pb)
	registryMu.Unlock()
}

// peerState holds per-subchannel load-balancing state. All fields are
// read by the pick hot path on every RPC, so they are updated with
// atomics instead of a mutex.
type peerState struct {
	// addr is the resolver address this SubConn was created for.
	// Captured at pickerBuilder.Build time; purely for observability.
	addr string

	// inFlight counts RPCs currently outstanding on this subchannel.
	// Incremented at Pick, decremented at the Done callback.
	inFlight atomic.Int64

	// ewmaBits stores the EWMA latency in nanoseconds as
	// math.Float64bits, so it can be updated with a CAS loop and read
	// with a plain atomic load.
	ewmaBits atomic.Uint64

	// samples counts completed Done calls. Used for cold-start
	// gating; once it passes coldStartSamples the ewma is trusted.
	samples atomic.Int32

	// ejectedUntilUnixNano is nonzero while this peer is excluded from
	// the pick pool. Set by observe when a wedged or systematically
	// slow RPC finishes; cleared by wallclock passing the stored time.
	ejectedUntilUnixNano atomic.Int64

	// probationUntilUnixNano is the wallclock deadline until which
	// this peer, once re-admitted after an ejection, receives a
	// multiplicative score penalty. Always extends past
	// ejectedUntilUnixNano so the two windows do not overlap.
	probationUntilUnixNano atomic.Int64

	// concurrencyLimitBits stores the AIMD cap L as math.Float64bits.
	// Zero means "not initialized"; readers treat that as aimdL0.
	// Updated via CAS in adjustLimit so racing completed-RPC
	// callbacks do not lose adjustments.
	concurrencyLimitBits atomic.Uint64

	// baselineBits stores the peer's minimum observed RPC duration
	// as math.Float64bits. Anchors the queue-delay signal so that
	// fleet-wide overload, which inflates EWMA everywhere at once,
	// cannot disguise queue build-up as normal latency. Updated
	// monotonically downward via CAS in observe(); never drifts
	// upward for the duration of a single siso build.
	baselineBits atomic.Uint64

	// slowStartDone goes from false (slow-start regime, doubling on
	// every grow tick) to true (AIMD additive regime, +1/L on every
	// grow tick) on the first shrink signal. Reset to false on
	// eject() so a re-admitted peer rediscovers its operating point
	// by doubling again rather than crawling up additively.
	slowStartDone atomic.Bool

	// throttleSkips counts picks where this peer was excluded from
	// the P2C candidate pool because inFlight met or exceeded L.
	// Observability only. Incremented even if the pick later falls
	// back to the unfiltered set; the skip itself is the signal of
	// interest.
	throttleSkips atomic.Int64

	// maxInFlightObserved is the high-water mark of concurrent
	// in-flight RPCs on this peer. Observability only; useful for
	// confirming L_max is not the active constraint.
	maxInFlightObserved atomic.Int64

	// Observability-only. picksWon counts P2C comparisons this peer
	// won and got the RPC; picksLost counts comparisons where this
	// peer was the rejected candidate; soloPicks counts picks where
	// no real competition happened (fleet of one). ejections counts
	// how many times this peer has been sent to the cooldown list.
	picksWon  atomic.Int64
	picksLost atomic.Int64
	soloPicks atomic.Int64
	ejections atomic.Int64
}

// isEjected reports whether the peer is currently in the ejection
// cooldown. Reads ejectedUntilUnixNano with no lock.
func (ps *peerState) isEjected() bool {
	until := ps.ejectedUntilUnixNano.Load()
	if until == 0 {
		return false
	}
	return time.Now().UnixNano() < until
}

// isOnProbation reports whether the peer is past its ejection
// cooldown but still inside the probation window. A peer that is
// currently ejected is not considered "on probation": callers check
// isEjected first to exclude from the pick pool entirely, then check
// isOnProbation to decide whether to penalize the pick score.
func (ps *peerState) isOnProbation() bool {
	now := time.Now().UnixNano()
	if now < ps.ejectedUntilUnixNano.Load() {
		return false
	}
	until := ps.probationUntilUnixNano.Load()
	if until == 0 {
		return false
	}
	return now < until
}

// eject marks the peer ejected for ejectionCooldown starting now and
// schedules a probation window to follow. No-op if the peer is
// already inside a cooldown: under c=1024 a slow peer can have dozens
// of RPCs in flight whose Done callbacks each independently meet the
// eject condition, and without this guard the ejections counter
// inflates by the in-flight count and the deadline thrashes. The CAS
// gives strict "one bump per cooldown cycle" semantics across racing
// callers.
func (ps *peerState) eject() {
	now := time.Now()
	newEjectedUntil := now.Add(ejectionCooldown).UnixNano()
	for {
		old := ps.ejectedUntilUnixNano.Load()
		if old != 0 && now.UnixNano() < old {
			return
		}
		if ps.ejectedUntilUnixNano.CompareAndSwap(old, newEjectedUntil) {
			break
		}
	}
	ps.probationUntilUnixNano.Store(now.Add(ejectionCooldown + probationDuration).UnixNano())
	// Reset the AIMD cap so the peer, when re-admitted after the
	// cooldown, starts probing with the seed value instead of
	// flooding back at its pre-eject L.
	ps.concurrencyLimitBits.Store(math.Float64bits(aimdL0))
	// Re-enter slow-start so the returnee climbs back to its
	// operating point by doubling rather than crawling additively.
	ps.slowStartDone.Store(false)
	ps.ejections.Add(1)
}

// loadEwma reads the peer's EWMA as a time.Duration.
func (ps *peerState) loadEwma() time.Duration {
	bits := ps.ewmaBits.Load()
	return time.Duration(math.Float64frombits(bits))
}

// loadConcurrencyLimit reads the peer's AIMD cap L. An uninitialized
// peer (bits == 0) reports the seed value aimdL0 rather than 0 so
// pickers cannot accidentally treat a fresh peer as fully blocked.
func (ps *peerState) loadConcurrencyLimit() float64 {
	bits := ps.concurrencyLimitBits.Load()
	if bits == 0 {
		return aimdL0
	}
	return math.Float64frombits(bits)
}

// loadBaseline reads the peer's minimum-observed duration. Zero
// means no sample has been recorded yet; callers should treat that
// as "skip adjustLimit". Anchors the queue-delay signal used by
// adjustLimit, so a fleet-wide overload cannot contaminate it.
func (ps *peerState) loadBaseline() time.Duration {
	return time.Duration(math.Float64frombits(ps.baselineBits.Load()))
}

// adjustLimit updates the AIMD cap L in response to one completed
// RPC of duration dur. The signal is the TCP-Vegas queue delay:
//
//	queue_delay = dur - baseline
//
// where baseline is this peer's minimum observed duration (loaded
// from baselineBits). queue_delay < aimdAlpha grows L; queue_delay
// > aimdBeta shrinks L multiplicatively. Samples in the middle
// band leave L unchanged.
//
// Until the first shrink, growth is slow-start (L doubles); after
// that it is classic AIMD additive (+1/L). The slow-start flag is
// reset on eject() so a re-admitted peer does slow-start again.
//
// Safe for concurrent callers via CAS on concurrencyLimitBits.
func (ps *peerState) adjustLimit(dur time.Duration) {
	baseline := ps.loadBaseline()
	if baseline <= 0 {
		return
	}
	queueDelay := dur - baseline
	var grow, shrink bool
	switch {
	case queueDelay < aimdAlpha:
		grow = true
	case queueDelay > aimdBeta:
		shrink = true
	default:
		return
	}
	if shrink {
		ps.slowStartDone.Store(true)
	}
	slowStart := !ps.slowStartDone.Load()
	for {
		oldBits := ps.concurrencyLimitBits.Load()
		oldL := aimdL0
		if oldBits != 0 {
			oldL = math.Float64frombits(oldBits)
		}
		var newL float64
		switch {
		case grow && slowStart:
			newL = oldL * 2
		case grow:
			newL = oldL + 1.0/oldL
		case shrink:
			newL = oldL * aimdDecay
		}
		if newL < aimdLMin {
			newL = aimdLMin
		}
		if newL > aimdLMax {
			newL = aimdLMax
		}
		if ps.concurrencyLimitBits.CompareAndSwap(oldBits, math.Float64bits(newL)) {
			return
		}
	}
}

// observe records one completed RPC's latency into the EWMA, tracks
// the per-peer baseline (minimum seen), and bumps the sample count.
// Safe for concurrent callers.
func (ps *peerState) observe(dur time.Duration) {
	samples := ps.samples.Add(1)
	// EWMA update.
	for {
		old := ps.ewmaBits.Load()
		oldVal := math.Float64frombits(old)
		var newVal float64
		if samples <= coldStartSamples {
			// Seed the EWMA directly from early samples so we
			// converge quickly out of cold start.
			newVal = float64(dur)
		} else {
			newVal = ewmaAlpha*float64(dur) + (1-ewmaAlpha)*oldVal
		}
		if ps.ewmaBits.CompareAndSwap(old, math.Float64bits(newVal)) {
			break
		}
	}
	// Baseline update. Monotonic downward: a faster sample replaces
	// the baseline, a slower one is ignored. Siso builds are minutes-
	// long so a pure minimum gives a stable anchor without needing a
	// decay mechanism whose timing is hard to tune.
	sample := float64(dur)
	for {
		old := ps.baselineBits.Load()
		if old != 0 {
			oldMin := math.Float64frombits(old)
			if sample >= oldMin {
				return
			}
		}
		if ps.baselineBits.CompareAndSwap(old, math.Float64bits(sample)) {
			return
		}
	}
}

// pickerBuilder is the base.PickerBuilder that preserves per-SubConn
// state across picker rebuilds. The base balancer calls Build every
// time the ready set changes; we look up existing peerState for
// surviving SubConns so their EWMA and sample history carry over.
type pickerBuilder struct {
	mu    sync.Mutex
	peers map[balancer.SubConn]*peerState

	// aimdEnabled controls whether the AIMD per-peer concurrency
	// filter runs in Pick. Captured at Build() from the package
	// flag; never mutated afterwards.
	aimdEnabled bool

	// Aggregate counters persisted across picker rebuilds. Used by
	// Dump for observability.
	totalPicks    atomic.Int64
	coldStartUses atomic.Int64 // a P2C comparison where at least one candidate was in cold start
}

func (pb *pickerBuilder) Build(info base.PickerBuildInfo) balancer.Picker {
	pb.mu.Lock()
	defer pb.mu.Unlock()

	// Rebuild the peers map to only contain SubConns that are
	// currently ready. Surviving entries keep their accumulated state.
	next := make(map[balancer.SubConn]*peerState, len(info.ReadySCs))
	for sc, sci := range info.ReadySCs {
		if ps, ok := pb.peers[sc]; ok {
			next[sc] = ps
			continue
		}
		next[sc] = &peerState{addr: sci.Address.Addr}
	}
	pb.peers = next

	scs := make([]balancer.SubConn, 0, len(next))
	for sc := range next {
		scs = append(scs, sc)
	}

	return &picker{
		pb:            pb,
		scs:           scs,
		peers:         next,
		rng:           rand.New(rand.NewSource(time.Now().UnixNano())),
		coldStartEwma: fleetMedianEwma(next),
	}
}

// fleetMedianEwma computes the median EWMA across peers that have
// crossed cold-start. New peers will be scored against this value so
// they are competitive but not dominant.
func fleetMedianEwma(peers map[balancer.SubConn]*peerState) time.Duration {
	durs := make([]time.Duration, 0, len(peers))
	for _, ps := range peers {
		if ps.samples.Load() >= coldStartSamples {
			durs = append(durs, ps.loadEwma())
		}
	}
	if len(durs) == 0 {
		return defaultColdEwma
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	return durs[len(durs)/2]
}

// picker implements balancer.Picker. Pick runs on every RPC so its
// hot path must be cheap: the body is O(1) with two random reads and
// two atomic loads per candidate.
type picker struct {
	pb    *pickerBuilder // for incrementing aggregate counters
	scs   []balancer.SubConn
	peers map[balancer.SubConn]*peerState

	mu            sync.Mutex // protects rng; rng is not safe for concurrent use
	rng           *rand.Rand
	coldStartEwma time.Duration
}

func (p *picker) Pick(_ balancer.PickInfo) (balancer.PickResult, error) {
	if len(p.scs) == 0 {
		return balancer.PickResult{}, balancer.ErrNoSubConnAvailable
	}

	// Build the live set by filtering currently-ejected peers. If all
	// peers are ejected (should not happen given canEjectAnother's
	// guard, but defend against it) fall back to the full set rather
	// than returning ErrNoSubConnAvailable.
	live := make([]balancer.SubConn, 0, len(p.scs))
	for _, sc := range p.scs {
		if !p.peers[sc].isEjected() {
			live = append(live, sc)
		}
	}
	if len(live) == 0 {
		live = p.scs
	}
	// With AIMD on, narrow the P2C candidate pool to peers that still
	// have headroom under their concurrency cap. filterByAIMDCap
	// falls back to the unfiltered set if every live peer is at cap,
	// so picks never stall on fleet-wide saturation.
	samplePool := live
	if p.pb.aimdEnabled {
		samplePool = p.filterByAIMDCap(live)
	}
	n := len(samplePool)

	p.pb.totalPicks.Add(1)
	var chosen balancer.SubConn
	if n == 1 {
		chosen = samplePool[0]
		p.peers[chosen].soloPicks.Add(1)
	} else {
		var a, b balancer.SubConn
		if n == 2 {
			a, b = samplePool[0], samplePool[1]
		} else {
			p.mu.Lock()
			i := p.rng.Intn(n)
			j := p.rng.Intn(n - 1)
			p.mu.Unlock()
			if j >= i {
				j++
			}
			a, b = samplePool[i], samplePool[j]
		}
		psa, psb := p.peers[a], p.peers[b]
		if psa.samples.Load() < coldStartSamples || psb.samples.Load() < coldStartSamples {
			p.pb.coldStartUses.Add(1)
		}
		if p.score(psa) <= p.score(psb) {
			chosen = a
			psa.picksWon.Add(1)
			psb.picksLost.Add(1)
		} else {
			chosen = b
			psb.picksWon.Add(1)
			psa.picksLost.Add(1)
		}
	}

	ps := p.peers[chosen]
	nowInFlight := ps.inFlight.Add(1)
	// Best-effort high-water tracking. A racing concurrent pick can
	// lose an update here, but the approximation is good enough for
	// post-run observability and avoids a CAS loop on the hot path.
	if prev := ps.maxInFlightObserved.Load(); nowInFlight > prev {
		ps.maxInFlightObserved.Store(nowInFlight)
	}
	start := time.Now()

	return balancer.PickResult{
		SubConn: chosen,
		Done: func(info balancer.DoneInfo) {
			ps.inFlight.Add(-1)
			dur := time.Since(start)
			capped := dur
			if capped > maxSampleDuration {
				capped = maxSampleDuration
			}
			// Record the latency on both success and error. Errors
			// with long wall times represent genuine stalls (typical
			// of the ByteStream inactivity watchdog firing with
			// Aborted) and the peer should pay for them via the
			// EWMA, so P2C shifts traffic away on retry.
			ps.observe(capped)

			// AIMD cap adjustment. The signal is queue delay against
			// the peer's own baseline (set by observe above), so no
			// fleet-wide reference is needed here.
			if p.pb.aimdEnabled {
				ps.adjustLimit(dur)
			}

			// Explicit ejection signals.
			if info.Err != nil && dur >= ejectOnErrorThreshold && p.canEjectAnother() {
				// Watchdog-style stall: known-bad peer, cool it off.
				// canEjectAnother keeps at least minLivePeers live
				// during a fleet-wide outage; Pick still falls back
				// to the full set if every peer somehow ends up out.
				ps.eject()
				return
			}
			// EWMA-based ejection for persistently slow peers. Only
			// applies after cold start so new peers don't get
			// booted on their first sample. We compute the fleet
			// median live rather than using the picker-build-time
			// snapshot (which is 100ms by default and makes every
			// real-world EWMA look catastrophically slow). Guarded
			// so at least half the fleet stays live.
			if ps.samples.Load() > coldStartSamples {
				if median := p.liveMedianEwma(); median > 0 &&
					float64(ps.loadEwma()) > slowPeerRatio*float64(median) &&
					p.canEjectAnother() {
					ps.eject()
				}
			}
		},
	}, nil
}

// filterByAIMDCap returns live with peers whose inFlight has reached
// their AIMD cap L removed. Every removed peer's throttleSkips
// counter is bumped. If the filter would leave no candidates at all
// (fleet-wide saturation) live is returned unchanged so picks never
// stall: AIMD is advisory, not a hard block on progress.
//
// Safe for concurrent callers: loadConcurrencyLimit, inFlight.Load,
// and throttleSkips.Add are all atomic.
func (p *picker) filterByAIMDCap(live []balancer.SubConn) []balancer.SubConn {
	available := make([]balancer.SubConn, 0, len(live))
	for _, sc := range live {
		ps := p.peers[sc]
		if float64(ps.inFlight.Load()) < ps.loadConcurrencyLimit() {
			available = append(available, sc)
		} else {
			ps.throttleSkips.Add(1)
		}
	}
	if len(available) == 0 {
		return live
	}
	return available
}

// canEjectAnother reports whether ejecting one more peer is allowed
// under the fleet's current ejection state. It delegates to
// canEjectOne, which encodes the policy as pure integer arithmetic
// over (total, ejected) so it can be unit-tested directly.
func (p *picker) canEjectAnother() bool {
	total := len(p.scs)
	ejected := 0
	for _, sc := range p.scs {
		if p.peers[sc].isEjected() {
			ejected++
		}
	}
	return canEjectOne(total, ejected)
}

// canEjectOne returns whether a fleet of total peers with ejected
// already out can eject one more without violating either the
// minLivePeers floor or the maxEjection{Num,Denom} fraction cap.
//
// Tiny fleets hit the floor first: a 2-peer fleet can never eject
// anyone. Larger fleets are bounded by the fraction cap: 8 peers at
// 40% = 3 ejected max, 10 peers at 40% = 4 ejected max.
func canEjectOne(total, ejected int) bool {
	if total-ejected-1 < minLivePeers {
		return false
	}
	// Require (ejected+1)/total <= maxEjectionNumerator/maxEjectionDenominator.
	return (ejected+1)*maxEjectionDenominator <= total*maxEjectionNumerator
}

// liveMedianEwma computes the current fleet-median EWMA across peers
// that have crossed cold-start. Called on the observe path (not the
// pick hot path) so O(peers) linear work is fine. Returns 0 when no
// peer has enough samples.
func (p *picker) liveMedianEwma() time.Duration {
	durs := make([]time.Duration, 0, len(p.peers))
	for _, other := range p.peers {
		if other.samples.Load() >= coldStartSamples {
			durs = append(durs, other.loadEwma())
		}
	}
	if len(durs) == 0 {
		return 0
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	return durs[len(durs)/2]
}

// score returns (in_flight + 1) * effective_ewma, multiplied by
// probationPenalty when the peer is inside the probation window
// after an ejection.
//
// A peer's own EWMA is trusted from the first completed RPC onward.
// observe() seeds the EWMA directly from each of the first
// coldStartSamples observations (no blending), so one sample already
// produces a meaningful score. Only genuinely fresh peers (samples
// == 0, meaning ewma_bits is still zero) fall back to the picker's
// cached fleet-median estimate; without that fallback a brand-new
// peer would score at 0 and dominate every pairing.
//
// The earlier, wider "all cold-start peers get the fleet-median"
// rule caused a backwards share bias at high concurrency: slow
// peers scored at the stale 100ms default while fast peers, which
// accumulated samples first, were already scored at their real
// (higher) EWMA, so slow peers won until everyone graduated.
func (p *picker) score(ps *peerState) float64 {
	in := ps.inFlight.Load() + 1
	var ewma time.Duration
	if ps.samples.Load() == 0 {
		ewma = p.coldStartEwma
	} else {
		ewma = ps.loadEwma()
	}
	s := float64(in) * float64(ewma)
	if ps.isOnProbation() {
		s *= probationPenalty
	}
	return s
}

// Dump writes a human-readable summary of the latency_aware
// balancer's per-peer state to w. Intended to be called at siso
// shutdown, next to rpcstats.Recorder.Print. Safe for concurrent use.
//
// Each registered balancer (one per ClientConn; siso's bulkhead
// creates two) gets its own section with a peer-level table of
// samples, in-flight-at-shutdown, EWMA, picks_won, picks_lost,
// solo_picks, and share of total picks.
func Dump(w io.Writer) {
	registryMu.Lock()
	pbs := append([]*pickerBuilder(nil), registry...)
	registryMu.Unlock()
	if len(pbs) == 0 {
		return
	}
	fmt.Fprintf(w, "\nlatency_aware balancer state: %d registered\n", len(pbs))
	active := 0
	for i, pb := range pbs {
		pb.mu.Lock()
		total := pb.totalPicks.Load()
		cold := pb.coldStartUses.Load()
		peers := make([]*peerState, 0, len(pb.peers))
		for _, ps := range pb.peers {
			peers = append(peers, ps)
		}
		pb.mu.Unlock()
		if total == 0 {
			// Quiescent balancer from a prior rebuild; nothing
			// interesting to report.
			continue
		}
		active++

		sort.Slice(peers, func(i, j int) bool {
			return peers[i].picksWon.Load()+peers[i].soloPicks.Load() >
				peers[j].picksWon.Load()+peers[j].soloPicks.Load()
		})
		fmt.Fprintf(w, "  balancer #%d: total_picks=%d cold_start_comparisons=%d peers=%d aimd=%v\n",
			i, total, cold, len(peers), pb.aimdEnabled)
		fmt.Fprintf(w, "  %-42s %7s %9s %5s %6s %10s %10s %7s %6s %5s %6s %6s %6s\n",
			"peer", "samples", "in_flight", "L", "maxIF", "ewma", "baseline", "share", "win%", "ejcts", "state", "throt", "won/lost")
		for _, ps := range peers {
			won := ps.picksWon.Load()
			lost := ps.picksLost.Load()
			solo := ps.soloPicks.Load()
			gotIt := won + solo
			share := 0.0
			if total > 0 {
				share = 100 * float64(gotIt) / float64(total)
			}
			winRate := 0.0
			if comparisons := won + lost; comparisons > 0 {
				winRate = 100 * float64(won) / float64(comparisons)
			}
			state := ""
			switch {
			case ps.isEjected():
				state = "eject"
			case ps.isOnProbation():
				state = "probn"
			}
			fmt.Fprintf(w, "  %-42s %7d %9d %5.1f %6d %10s %10s %6.1f%% %5.1f%% %5d %6s %6d %5d/%d\n",
				ps.addr,
				ps.samples.Load(),
				ps.inFlight.Load(),
				ps.loadConcurrencyLimit(),
				ps.maxInFlightObserved.Load(),
				ps.loadEwma().Round(time.Millisecond),
				ps.loadBaseline().Round(time.Millisecond),
				share, winRate,
				ps.ejections.Load(), state,
				ps.throttleSkips.Load(),
				won, lost)
		}
	}
	if active == 0 {
		fmt.Fprintf(w, "  (no active balancers recorded picks)\n")
	}
}
