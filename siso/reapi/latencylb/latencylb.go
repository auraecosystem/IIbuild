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
	// pick pool before being re-admitted. A returning peer is
	// automatically re-probed the next time P2C happens to sample it.
	ejectionCooldown = 30 * time.Second
)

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
		peers: make(map[balancer.SubConn]*peerState),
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

// eject marks the peer ejected for ejectionCooldown starting now and
// bumps the ejection counter for Dump. Idempotent under racing
// callers; the latest writer wins.
func (ps *peerState) eject() {
	ps.ejectedUntilUnixNano.Store(time.Now().Add(ejectionCooldown).UnixNano())
	ps.ejections.Add(1)
}

// loadEwma reads the peer's EWMA as a time.Duration.
func (ps *peerState) loadEwma() time.Duration {
	bits := ps.ewmaBits.Load()
	return time.Duration(math.Float64frombits(bits))
}

// observe records one completed RPC's latency into the EWMA and bumps
// the sample count. Safe for concurrent callers.
func (ps *peerState) observe(dur time.Duration) {
	samples := ps.samples.Add(1)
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
	n := len(live)

	p.pb.totalPicks.Add(1)
	var chosen balancer.SubConn
	if n == 1 {
		chosen = live[0]
		p.peers[chosen].soloPicks.Add(1)
	} else {
		var a, b balancer.SubConn
		if n == 2 {
			a, b = live[0], live[1]
		} else {
			p.mu.Lock()
			i := p.rng.Intn(n)
			j := p.rng.Intn(n - 1)
			p.mu.Unlock()
			if j >= i {
				j++
			}
			a, b = live[i], live[j]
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
	ps.inFlight.Add(1)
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

			// Explicit ejection signals.
			if info.Err != nil && dur >= ejectOnErrorThreshold {
				// Watchdog-style stall: know-bad peer, cool it off.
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

// canEjectAnother returns true when ejecting one more peer would
// still leave strictly more than half the fleet live. Prevents a
// cascade that empties the pool on a slow-for-everyone day.
func (p *picker) canEjectAnother() bool {
	live := 0
	for _, sc := range p.scs {
		if !p.peers[sc].isEjected() {
			live++
		}
	}
	return live > len(p.scs)/2+1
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

// score returns (in_flight + 1) * effective_ewma. Peers still in
// cold start use the picker's cached fleet-median EWMA so they enter
// the pool gradually instead of either starving or dominating.
func (p *picker) score(ps *peerState) float64 {
	in := ps.inFlight.Load() + 1
	var ewma time.Duration
	if ps.samples.Load() < coldStartSamples {
		ewma = p.coldStartEwma
	} else {
		ewma = ps.loadEwma()
	}
	return float64(in) * float64(ewma)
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
		fmt.Fprintf(w, "  balancer #%d: total_picks=%d cold_start_comparisons=%d peers=%d\n",
			i, total, cold, len(peers))
		fmt.Fprintf(w, "  %-42s %7s %9s %10s %7s %6s %5s %5s %6s\n",
			"peer", "samples", "in_flight", "ewma", "share", "win%", "ejcts", "ejctd", "won/lost")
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
			ejectedNow := ""
			if ps.isEjected() {
				ejectedNow = "yes"
			}
			fmt.Fprintf(w, "  %-42s %7d %9d %10s %6.1f%% %5.1f%% %5d %5s %5d/%d\n",
				ps.addr,
				ps.samples.Load(),
				ps.inFlight.Load(),
				ps.loadEwma().Round(time.Millisecond),
				share, winRate,
				ps.ejections.Load(), ejectedNow,
				won, lost)
		}
	}
	if active == 0 {
		fmt.Fprintf(w, "  (no active balancers recorded picks)\n")
	}
}
