// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package rpcstats is a gRPC stats.Handler that records per-attempt RPC
// timing, status codes, payload sizes, and remote peer distribution.
//
// grpc-go's retry middleware retries internally and only surfaces the
// final result to the caller. Recorder observes each attempt's Begin/End
// pair so retries, DeadlineExceeded, Aborted, and Canceled events are
// visible even when the service-config retry policy succeeds on a later
// attempt.
//
// Typical use:
//
//	rec := rpcstats.New()
//	opt := reapi.Option{StatsHandler: rec, ...}
//	...
//	f, _ := os.Create("/tmp/siso_grpc_stats.txt")
//	rec.Print(f)
package rpcstats

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
)

// Recorder is a gRPC stats.Handler that aggregates per-attempt RPC events.
// Safe for concurrent use.
type Recorder struct {
	mu         sync.Mutex
	byCode     map[codes.Code]int64
	byMethod   map[string]*methodStats
	hist       LatencyHist
	remoteConn map[string]int64
	byPeer     map[string]*peerStats
	// events are named counters that code outside the stats.Handler
	// path can bump via AddEvent. Used for things like "the ByteStream
	// inactivity watchdog fired" which are not RPC-attempt events but
	// are useful to co-locate in the same dump file.
	events map[string]int64
	start  time.Time
}

type methodStats struct {
	attempts int64
	byCode   map[codes.Code]int64
	hist     LatencyHist
	// Sub-phase histograms split the per-attempt latency into client-
	// side queueing, server processing + network RTT, and body
	// streaming. Helpful for attributing where tail latency comes from.
	histQueue   LatencyHist // Begin -> OutHeader: client-side queue wait
	histService LatencyHist // OutHeader -> InHeader: server time + RTT
	histBody    LatencyHist // InHeader -> End: response body streaming
	bytesIn     int64
	bytesOut    int64
}

// peerStats aggregates bytes, attempt counts, and latency per remote
// subchannel address. Populated by attributing each RPC's payload and
// End events to the RemoteAddr observed in OutHeader.
type peerStats struct {
	attempts int64
	bytesIn  int64
	bytesOut int64
	// Per-peer latency histograms. total is Begin to End; service is
	// OutHeader to InHeader (server time + RTT). Kept separate from
	// methodStats so we can see which peer drives a given latency
	// bucket independently of the method split.
	hist        LatencyHist
	histService LatencyHist
}

// New returns a Recorder with its clock anchored at call time. Print
// reports wall time relative to this anchor.
func New() *Recorder {
	return &Recorder{
		byCode:     make(map[codes.Code]int64),
		byMethod:   make(map[string]*methodStats),
		remoteConn: make(map[string]int64),
		byPeer:     make(map[string]*peerStats),
		events:     make(map[string]int64),
		start:      time.Now(),
	}
}

// AddEvent bumps the named counter by delta. Intended for call sites
// outside the gRPC stats.Handler path that want their occurrences to
// land in the same /tmp/siso_grpc_stats.txt file. Safe for concurrent
// use.
func (r *Recorder) AddEvent(name string, delta int64) {
	r.mu.Lock()
	r.events[name] += delta
	r.mu.Unlock()
}

type rpcMethodKey struct{}

// rpcState is the per-attempt scratch space that HandleRPC updates in
// place. TagRPC installs a fresh one on each attempt so payload byte
// events can be attributed to the peer seen in OutHeader and phase
// timings can be split out at End.
type rpcState struct {
	mu            sync.Mutex
	peerAddr      string
	outHeaderTime time.Time
	inHeaderTime  time.Time
	bytesIn       int64
	bytesOut      int64
}

type rpcStateKey struct{}

// TagRPC implements stats.Handler. Stashes the method name plus a fresh
// per-attempt scratch struct in context so HandleRPC can attribute
// events per-method and per-peer.
func (r *Recorder) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	ctx = context.WithValue(ctx, rpcMethodKey{}, info.FullMethodName)
	return context.WithValue(ctx, rpcStateKey{}, &rpcState{})
}

// HandleRPC implements stats.Handler. Records End (code, duration) and
// accumulates per-method and per-peer payload byte counts. OutHeader
// is the first event that carries the peer RemoteAddr, so we capture
// it and flush the running byte totals into the per-peer table at End.
func (r *Recorder) HandleRPC(ctx context.Context, s stats.RPCStats) {
	method, _ := ctx.Value(rpcMethodKey{}).(string)
	st, _ := ctx.Value(rpcStateKey{}).(*rpcState)
	switch v := s.(type) {
	case *stats.OutHeader:
		if st != nil {
			now := time.Now()
			st.mu.Lock()
			st.outHeaderTime = now
			if v.RemoteAddr != nil {
				st.peerAddr = v.RemoteAddr.String()
			}
			st.mu.Unlock()
		}
	case *stats.InHeader:
		if st != nil {
			now := time.Now()
			st.mu.Lock()
			st.inHeaderTime = now
			st.mu.Unlock()
		}
	case *stats.End:
		code := status.Code(v.Error)
		dur := v.EndTime.Sub(v.BeginTime)
		var peer string
		var bIn, bOut int64
		var outHdr, inHdr time.Time
		if st != nil {
			st.mu.Lock()
			peer = st.peerAddr
			bIn = st.bytesIn
			bOut = st.bytesOut
			outHdr = st.outHeaderTime
			inHdr = st.inHeaderTime
			st.mu.Unlock()
		}
		r.mu.Lock()
		r.byCode[code]++
		r.hist.Observe(dur)
		ms := r.methodStats(method)
		ms.attempts++
		ms.byCode[code]++
		ms.hist.Observe(dur)
		// Phase splits: only observe when we have the relevant
		// timestamps. Errors before OutHeader (e.g., dial failure)
		// leave outHdr zero; streams that End before InHeader fires
		// leave inHdr zero.
		if !outHdr.IsZero() {
			ms.histQueue.Observe(outHdr.Sub(v.BeginTime))
			if !inHdr.IsZero() {
				ms.histService.Observe(inHdr.Sub(outHdr))
				ms.histBody.Observe(v.EndTime.Sub(inHdr))
			}
		}
		if peer != "" {
			ps, ok := r.byPeer[peer]
			if !ok {
				ps = &peerStats{}
				r.byPeer[peer] = ps
			}
			ps.attempts++
			ps.bytesIn += bIn
			ps.bytesOut += bOut
			ps.hist.Observe(dur)
			if !outHdr.IsZero() && !inHdr.IsZero() {
				ps.histService.Observe(inHdr.Sub(outHdr))
			}
		}
		r.mu.Unlock()
	case *stats.OutPayload:
		wl := int64(v.WireLength)
		r.mu.Lock()
		r.methodStats(method).bytesOut += wl
		r.mu.Unlock()
		if st != nil {
			st.mu.Lock()
			st.bytesOut += wl
			st.mu.Unlock()
		}
	case *stats.InPayload:
		wl := int64(v.WireLength)
		r.mu.Lock()
		r.methodStats(method).bytesIn += wl
		r.mu.Unlock()
		if st != nil {
			st.mu.Lock()
			st.bytesIn += wl
			st.mu.Unlock()
		}
	}
}

// methodStats looks up or creates the per-method record. Caller must hold r.mu.
func (r *Recorder) methodStats(method string) *methodStats {
	ms, ok := r.byMethod[method]
	if !ok {
		ms = &methodStats{byCode: make(map[codes.Code]int64)}
		r.byMethod[method] = ms
	}
	return ms
}

// TagConn implements stats.Handler. Records each unique remote peer
// address. With google.golang.org/api/transport/grpc.DialPool, each pool
// slot is its own ClientConn, so different slots may dial different IPs.
func (r *Recorder) TagConn(ctx context.Context, info *stats.ConnTagInfo) context.Context {
	if info == nil || info.RemoteAddr == nil {
		return ctx
	}
	addr := info.RemoteAddr.String()
	r.mu.Lock()
	r.remoteConn[addr]++
	r.mu.Unlock()
	return ctx
}

// HandleConn implements stats.Handler. No-op: connection lifecycle is
// captured via TagConn; we don't need per-conn Begin/End for siso's use.
func (r *Recorder) HandleConn(context.Context, stats.ConnStats) {}

// Print writes a human-readable summary to w. Safe to call while other
// goroutines are still issuing RPCs: holds the recorder's lock for the
// duration of the write.
func (r *Recorder) Print(w io.Writer) {
	r.mu.Lock()
	defer r.mu.Unlock()

	wall := time.Since(r.start)
	fmt.Fprintf(w, "# gRPC stats per-attempt (retries counted individually)\n")
	fmt.Fprintf(w, "# wall=%s\n", wall.Truncate(time.Millisecond))

	var total int64
	for _, n := range r.byCode {
		total += n
	}
	fmt.Fprintf(w, "\ntotal attempts: %d\n", total)
	if total > 0 {
		codesList := make([]codes.Code, 0, len(r.byCode))
		for c := range r.byCode {
			codesList = append(codesList, c)
		}
		sort.Slice(codesList, func(i, j int) bool { return codesList[i] < codesList[j] })
		for _, c := range codesList {
			n := r.byCode[c]
			fmt.Fprintf(w, "  %-22s %d (%.2f%%)\n", c.String(), n, 100*float64(n)/float64(total))
		}
	}

	fmt.Fprintf(w, "\naggregate attempt latency:\n")
	r.hist.Print(w, "  ")

	if len(r.byPeer) > 0 {
		peers := make([]string, 0, len(r.byPeer))
		for p := range r.byPeer {
			peers = append(peers, p)
		}
		sort.Slice(peers, func(i, j int) bool {
			return r.byPeer[peers[i]].bytesIn > r.byPeer[peers[j]].bytesIn
		})
		var totalIn, totalOut int64
		for _, ps := range r.byPeer {
			totalIn += ps.bytesIn
			totalOut += ps.bytesOut
		}
		fmt.Fprintf(w, "\nper-peer traffic (attributed via OutHeader.RemoteAddr):\n")
		fmt.Fprintf(w, "  %-42s %10s %10s %10s %8s\n", "peer", "attempts", "rx_MB", "tx_MB", "rx_share")
		for _, p := range peers {
			ps := r.byPeer[p]
			share := 0.0
			if totalIn > 0 {
				share = 100 * float64(ps.bytesIn) / float64(totalIn)
			}
			fmt.Fprintf(w, "  %-42s %10d %10.1f %10.1f %7.1f%%\n",
				p, ps.attempts,
				float64(ps.bytesIn)/(1024*1024),
				float64(ps.bytesOut)/(1024*1024),
				share)
		}
		fmt.Fprintf(w, "  total: rx=%.1f MB, tx=%.1f MB across %d peers\n",
			float64(totalIn)/(1024*1024), float64(totalOut)/(1024*1024), len(peers))

		fmt.Fprintf(w, "\nper-peer latency (total, Begin to End):\n")
		fmt.Fprintf(w, "  %-42s %8s %9s %9s %9s %9s %10s\n",
			"peer", "n", "mean", "p50", "p90", "p99", "svc_p99")
		for _, p := range peers {
			ps := r.byPeer[p]
			fmt.Fprintf(w, "  %-42s %8d %9s %9s %9s %9s %10s\n",
				p, ps.attempts,
				ps.hist.Mean().Round(time.Millisecond),
				ps.hist.Quantile(0.50).Round(time.Millisecond),
				ps.hist.Quantile(0.90).Round(time.Millisecond),
				ps.hist.Quantile(0.99).Round(time.Millisecond),
				ps.histService.Quantile(0.99).Round(time.Millisecond))
		}
	}

	if len(r.remoteConn) > 0 {
		var totalSubchannels int64
		addrs := make([]string, 0, len(r.remoteConn))
		for addr := range r.remoteConn {
			addrs = append(addrs, addr)
			totalSubchannels += r.remoteConn[addr]
		}
		sort.Slice(addrs, func(i, j int) bool { return r.remoteConn[addrs[i]] > r.remoteConn[addrs[j]] })
		fmt.Fprintf(w, "\nremote backends: %d unique addr(s), %d subchannels total\n",
			len(r.remoteConn), totalSubchannels)
		show := len(addrs)
		if show > 12 {
			show = 12
		}
		for i := 0; i < show; i++ {
			fmt.Fprintf(w, "  %-42s %d\n", addrs[i], r.remoteConn[addrs[i]])
		}
		if show < len(addrs) {
			fmt.Fprintf(w, "  ... and %d more\n", len(addrs)-show)
		}
	}

	if len(r.events) > 0 {
		fmt.Fprintf(w, "\nevents:\n")
		names := make([]string, 0, len(r.events))
		for n := range r.events {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(w, "  %-36s %d\n", n, r.events[n])
		}
	}

	methods := make([]string, 0, len(r.byMethod))
	for m := range r.byMethod {
		methods = append(methods, m)
	}
	sort.Strings(methods)
	if len(methods) > 0 {
		fmt.Fprintf(w, "\nper-method:\n")
	}
	for _, m := range methods {
		ms := r.byMethod[m]
		var nonOK int64
		mcodes := make([]codes.Code, 0, len(ms.byCode))
		for c, n := range ms.byCode {
			mcodes = append(mcodes, c)
			if c != codes.OK {
				nonOK += n
			}
		}
		sort.Slice(mcodes, func(i, j int) bool { return mcodes[i] < mcodes[j] })
		fmt.Fprintf(w, "  %s: %d attempts, rx=%d tx=%d bytes\n", m, ms.attempts, ms.bytesIn, ms.bytesOut)
		if nonOK > 0 {
			for _, c := range mcodes {
				if c == codes.OK {
					continue
				}
				fmt.Fprintf(w, "    %-22s %d\n", c.String(), ms.byCode[c])
			}
		}
		fmt.Fprintf(w, "    latency (total, Begin to End):\n")
		ms.hist.Print(w, "      ")
		if ms.histQueue.Total() > 0 {
			fmt.Fprintf(w, "    queue wait (Begin to OutHeader):\n")
			ms.histQueue.Print(w, "      ")
		}
		if ms.histService.Total() > 0 {
			fmt.Fprintf(w, "    service + RTT (OutHeader to InHeader):\n")
			ms.histService.Print(w, "      ")
		}
		if ms.histBody.Total() > 0 {
			fmt.Fprintf(w, "    body (InHeader to End):\n")
			ms.histBody.Print(w, "      ")
		}
	}
}

// ErrorCount returns the count of attempts ending in the given code.
// Callers can use ErrorCount(codes.DeadlineExceeded) to surface the
// cmd-cache-miss DL events in a headline summary without parsing Print
// output.
func (r *Recorder) ErrorCount(c codes.Code) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byCode[c]
}

// TotalAttempts returns the total number of End events seen.
func (r *Recorder) TotalAttempts() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var t int64
	for _, n := range r.byCode {
		t += n
	}
	return t
}

// LatencyHist is a fixed-bucket histogram over durations.
type LatencyHist struct {
	counts [len(latencyBucketLabels)]int64
}

var latencyBucketsNs = [...]int64{
	int64(1 * time.Millisecond),
	int64(10 * time.Millisecond),
	int64(50 * time.Millisecond),
	int64(100 * time.Millisecond),
	int64(200 * time.Millisecond),
	int64(500 * time.Millisecond),
	int64(1 * time.Second),
	int64(2 * time.Second),
	int64(5 * time.Second),
	int64(10 * time.Second),
	int64(30 * time.Second),
	int64(60 * time.Second),
	int64(120 * time.Second),
}

var latencyBucketLabels = [...]string{
	"<1ms", "1-10ms", "10-50ms", "50-100ms", "100-200ms", "200-500ms",
	"500ms-1s", "1-2s", "2-5s", "5-10s", "10-30s", "30-60s", "60-120s",
	"120s+",
}

// Quantile returns the upper bound of the bucket that contains the
// q-quantile (e.g., 0.5 = median, 0.99 = p99). Approximate because
// the histogram is log-bucketed, but good enough for diagnosing
// per-peer tail latency. Returns 0 when no samples have been recorded.
func (h *LatencyHist) Quantile(q float64) time.Duration {
	total := h.Total()
	if total == 0 {
		return 0
	}
	if q <= 0 {
		return 0
	}
	if q > 1 {
		q = 1
	}
	target := int64(float64(total) * q)
	if target < 1 {
		target = 1
	}
	var cum int64
	for i, c := range h.counts {
		cum += c
		if cum >= target {
			if i < len(latencyBucketsNs) {
				return time.Duration(latencyBucketsNs[i])
			}
			// Overflow bucket: report twice the last threshold as a
			// deliberately coarse upper bound.
			return 2 * time.Duration(latencyBucketsNs[len(latencyBucketsNs)-1])
		}
	}
	return 0
}

// Mean returns the approximate arithmetic mean of recorded durations,
// using each bucket's upper bound as a representative value. Biased
// high for bucket-bounded samples but stable enough for relative
// comparisons.
func (h *LatencyHist) Mean() time.Duration {
	total := h.Total()
	if total == 0 {
		return 0
	}
	var sum int64
	for i, c := range h.counts {
		var v int64
		if i < len(latencyBucketsNs) {
			v = latencyBucketsNs[i]
		} else {
			v = 2 * latencyBucketsNs[len(latencyBucketsNs)-1]
		}
		sum += v * c
	}
	return time.Duration(sum / total)
}

// Observe records a duration into the appropriate bucket.
func (h *LatencyHist) Observe(d time.Duration) {
	ns := d.Nanoseconds()
	for i, b := range latencyBucketsNs {
		if ns < b {
			h.counts[i]++
			return
		}
	}
	h.counts[len(latencyBucketsNs)]++
}

// Total returns the number of observations recorded.
func (h *LatencyHist) Total() int64 {
	var t int64
	for _, c := range h.counts {
		t += c
	}
	return t
}

// Print writes the histogram to w with each line prefixed by indent.
func (h *LatencyHist) Print(w io.Writer, indent string) {
	total := h.Total()
	if total == 0 {
		fmt.Fprintf(w, "%s(no samples)\n", indent)
		return
	}
	var maxCount int64
	for _, c := range h.counts {
		if c > maxCount {
			maxCount = c
		}
	}
	const barWidth = 40
	for i, c := range h.counts {
		pct := 100 * float64(c) / float64(total)
		var bar string
		if maxCount > 0 && c > 0 {
			n := int(float64(c) / float64(maxCount) * barWidth)
			if n == 0 {
				n = 1
			}
			bar = strings.Repeat("#", n)
		}
		fmt.Fprintf(w, "%s%-10s %8d (%5.2f%%) %s\n", indent, latencyBucketLabels[i], c, pct, bar)
	}
}
