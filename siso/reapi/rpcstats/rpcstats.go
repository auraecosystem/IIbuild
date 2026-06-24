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
	// peerEvents is events split by peer address. Populated by
	// AddPeerEvent, which also bumps the same counter in events so the
	// aggregate view still exists. Nil-safe via lazy creation.
	peerEvents map[string]map[string]int64
	start      time.Time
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
	// Per-attempt payload size histograms. The raw totals above are
	// aggregate; these expose whether a method's byte spend comes from
	// many small RPCs or few large blobs. Only the relevant direction
	// is non-zero for any given method (ByteStream.Read is rx-heavy,
	// FindMissingBlobs is tx-heavy), so both are always present but
	// only the populated one is printed.
	histRxSize SizeHist
	histTxSize SizeHist
	// histRxRate is bytesIn / attempt duration, bucketed. Seeds the
	// "bytes/sec as the congestion signal" investigation: a healthy
	// link shows a narrow high-rate cluster, a saturated one shifts
	// left and spreads.
	histRxRate RateHist
	// sizeXLat is a (rx-size bucket, total-latency bucket) joint
	// count. Dense matrix; cheap because bucket counts are tiny.
	// Directly answers "do large blobs systematically show high
	// latency?" which the current scalar AIMD signal would see as
	// congestion.
	sizeXLat [sizeBucketCount][latencyBucketCount]int64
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

// AddPeerEvent bumps a named counter and attributes it to the peer
// observed on ctx's in-flight RPC (populated when OutHeader arrives).
// Bumps the aggregate event counter too, so callers that previously
// used AddEvent keep their existing totals.
//
// When no peer is attached (event fired before OutHeader or outside
// an RPC context) the counter still accrues in the aggregate events
// map but not in any per-peer row.
func (r *Recorder) AddPeerEvent(ctx context.Context, name string, delta int64) {
	st, _ := ctx.Value(rpcStateKey{}).(*rpcState)
	var peer string
	if st != nil {
		st.mu.Lock()
		peer = st.peerAddr
		st.mu.Unlock()
	}
	r.mu.Lock()
	r.events[name] += delta
	if peer != "" {
		if r.peerEvents == nil {
			r.peerEvents = make(map[string]map[string]int64)
		}
		m := r.peerEvents[peer]
		if m == nil {
			m = make(map[string]int64)
			r.peerEvents[peer] = m
		}
		m[name] += delta
	}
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
		// Per-attempt size + rate + joint histograms. Observe size
		// regardless of rx vs tx so the joint matrix is usable for
		// tx-heavy methods too; rate is rx-only because the controller
		// signal in question is download bandwidth.
		sizeIdx := sizeBucketIndex(bIn)
		if bIn > 0 {
			ms.histRxSize.count(sizeIdx)
		}
		if bOut > 0 {
			ms.histTxSize.count(sizeBucketIndex(bOut))
		}
		if bIn > 0 && dur > 0 {
			rate := int64(float64(bIn) / dur.Seconds())
			ms.histRxRate.count(rateBucketIndex(rate))
		}
		latIdx := latencyBucketIndex(dur)
		ms.sizeXLat[sizeIdx][latIdx]++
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
		if ms.histRxSize.Total() > 0 {
			fmt.Fprintf(w, "    rx payload size (per attempt):\n")
			ms.histRxSize.Print(w, "      ")
		}
		if ms.histTxSize.Total() > 0 {
			fmt.Fprintf(w, "    tx payload size (per attempt):\n")
			ms.histTxSize.Print(w, "      ")
		}
		if ms.histRxRate.Total() > 0 {
			fmt.Fprintf(w, "    rx rate (bytesIn/dur, per attempt):\n")
			ms.histRxRate.Print(w, "      ")
		}
		if ms.histRxSize.Total() > 0 {
			fmt.Fprintf(w, "    rx size x latency joint (counts):\n")
			printSizeXLat(w, "      ", &ms.sizeXLat)
		}
	}

	if len(r.peerEvents) > 0 {
		fmt.Fprintf(w, "\nper-peer events:\n")
		peers := make([]string, 0, len(r.peerEvents))
		for p := range r.peerEvents {
			peers = append(peers, p)
		}
		sort.Strings(peers)
		for _, p := range peers {
			m := r.peerEvents[p]
			names := make([]string, 0, len(m))
			for n := range m {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				fmt.Fprintf(w, "  %-42s %-36s %d\n", p, n, m[n])
			}
		}
	}
}

// printSizeXLat renders the size x latency joint matrix with size
// buckets as rows and latency buckets as columns. Empty rows and
// columns are collapsed to keep output compact; a method with no
// samples in the >64MB size buckets should not emit those rows.
func printSizeXLat(w io.Writer, indent string, m *[sizeBucketCount][latencyBucketCount]int64) {
	// Find non-empty columns (latency buckets).
	var colTotal [latencyBucketCount]int64
	for r := range sizeBucketCount {
		for c := range latencyBucketCount {
			colTotal[c] += m[r][c]
		}
	}
	activeCols := make([]int, 0, latencyBucketCount)
	for c, t := range colTotal {
		if t > 0 {
			activeCols = append(activeCols, c)
		}
	}
	if len(activeCols) == 0 {
		fmt.Fprintf(w, "%s(no samples)\n", indent)
		return
	}
	// Header row.
	fmt.Fprintf(w, "%s%-12s", indent, "size \\ lat")
	for _, c := range activeCols {
		fmt.Fprintf(w, " %10s", latencyBucketLabels[c])
	}
	fmt.Fprintln(w)
	// Data rows: skip empty rows.
	for r := range sizeBucketCount {
		var rowTotal int64
		for c := range latencyBucketCount {
			rowTotal += m[r][c]
		}
		if rowTotal == 0 {
			continue
		}
		fmt.Fprintf(w, "%s%-12s", indent, sizeBucketLabels[r])
		for _, c := range activeCols {
			v := m[r][c]
			if v == 0 {
				fmt.Fprintf(w, " %10s", ".")
			} else {
				fmt.Fprintf(w, " %10d", v)
			}
		}
		fmt.Fprintln(w)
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
	h.counts[latencyBucketIndex(d)]++
}

// latencyBucketIndex returns the bucket index for d. Exposed as a
// free function so joint histograms can share the classification
// without going through a LatencyHist value.
func latencyBucketIndex(d time.Duration) int {
	ns := d.Nanoseconds()
	for i, b := range latencyBucketsNs {
		if ns < b {
			return i
		}
	}
	return len(latencyBucketsNs)
}

// latencyBucketCount is the number of latency buckets including
// overflow. Used to dimension the sizeXLat joint matrix.
const latencyBucketCount = len(latencyBucketsNs) + 1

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
	printBuckets(w, indent, h.counts[:], latencyBucketLabels[:])
}

// printBuckets renders counts against labels as an ASCII bar chart.
// Shared between LatencyHist, SizeHist, and RateHist so they render
// identically.
func printBuckets(w io.Writer, indent string, counts []int64, labels []string) {
	var total, maxCount int64
	for _, c := range counts {
		total += c
		if c > maxCount {
			maxCount = c
		}
	}
	if total == 0 {
		fmt.Fprintf(w, "%s(no samples)\n", indent)
		return
	}
	const barWidth = 40
	labelWidth := 0
	for _, l := range labels {
		if len(l) > labelWidth {
			labelWidth = len(l)
		}
	}
	for i, c := range counts {
		pct := 100 * float64(c) / float64(total)
		var bar string
		if maxCount > 0 && c > 0 {
			n := int(float64(c) / float64(maxCount) * barWidth)
			if n == 0 {
				n = 1
			}
			bar = strings.Repeat("#", n)
		}
		fmt.Fprintf(w, "%s%-*s %8d (%5.2f%%) %s\n", indent, labelWidth, labels[i], c, pct, bar)
	}
}

// SizeHist is a log-bucketed histogram over payload byte counts.
// Same shape and printing conventions as LatencyHist so dump files
// read uniformly.
type SizeHist struct {
	counts [sizeBucketCount]int64
}

// sizeBucketsBytes are the upper edges (exclusive) of each size
// bucket. Chosen as powers of four so neighbouring buckets differ
// by 4x, giving enough resolution to distinguish "everything is
// small" from "a few very large blobs dominate" without a huge
// number of rows.
var sizeBucketsBytes = [...]int64{
	1 << 10,     // 1 KiB
	4 << 10,     // 4 KiB
	16 << 10,    // 16 KiB
	64 << 10,    // 64 KiB
	256 << 10,   // 256 KiB
	1 << 20,     // 1 MiB
	4 << 20,     // 4 MiB
	16 << 20,    // 16 MiB
	64 << 20,    // 64 MiB
	256 << 20,   // 256 MiB
}

var sizeBucketLabels = [...]string{
	"<1KB", "1-4KB", "4-16KB", "16-64KB", "64-256KB",
	"256KB-1MB", "1-4MB", "4-16MB", "16-64MB", "64-256MB", "256MB+",
}

const sizeBucketCount = len(sizeBucketsBytes) + 1

// sizeBucketIndex returns the bucket index for n bytes.
func sizeBucketIndex(n int64) int {
	for i, b := range sizeBucketsBytes {
		if n < b {
			return i
		}
	}
	return len(sizeBucketsBytes)
}

// Observe records a byte count into the appropriate bucket.
func (h *SizeHist) Observe(n int64) { h.counts[sizeBucketIndex(n)]++ }

// count bumps a bucket by index; for hot-path callers that already
// classified the sample (HandleRPC observes both the size bucket
// and the joint matrix row with the same index).
func (h *SizeHist) count(i int) { h.counts[i]++ }

// Total returns the number of observations recorded.
func (h *SizeHist) Total() int64 {
	var t int64
	for _, c := range h.counts {
		t += c
	}
	return t
}

// Print writes the histogram to w with each line prefixed by indent.
func (h *SizeHist) Print(w io.Writer, indent string) {
	printBuckets(w, indent, h.counts[:], sizeBucketLabels[:])
}

// RateHist is a log-bucketed histogram over rates in bytes per second.
// Used to bucket per-attempt download rate so a shift from "most
// blobs fetch at 50 MB/s" to "most at 5 MB/s" shows up as a visible
// left-migration of the distribution.
type RateHist struct {
	counts [rateBucketCount]int64
}

var rateBucketsBps = [...]int64{
	1 << 20,    // 1 MB/s
	4 << 20,    // 4 MB/s
	16 << 20,   // 16 MB/s
	64 << 20,   // 64 MB/s
	256 << 20,  // 256 MB/s
	1 << 30,    // 1 GB/s
}

var rateBucketLabels = [...]string{
	"<1MB/s", "1-4MB/s", "4-16MB/s", "16-64MB/s",
	"64-256MB/s", "256MB/s-1GB/s", "1GB/s+",
}

const rateBucketCount = len(rateBucketsBps) + 1

// rateBucketIndex returns the bucket index for a rate in bytes/sec.
func rateBucketIndex(bps int64) int {
	for i, b := range rateBucketsBps {
		if bps < b {
			return i
		}
	}
	return len(rateBucketsBps)
}

// count bumps a bucket by index.
func (h *RateHist) count(i int) { h.counts[i]++ }

// Observe records a rate in bytes/sec into the appropriate bucket.
func (h *RateHist) Observe(bps int64) { h.counts[rateBucketIndex(bps)]++ }

// Total returns the number of observations recorded.
func (h *RateHist) Total() int64 {
	var t int64
	for _, c := range h.counts {
		t += c
	}
	return t
}

// Print writes the histogram to w with each line prefixed by indent.
func (h *RateHist) Print(w io.Writer, indent string) {
	printBuckets(w, indent, h.counts[:], rateBucketLabels[:])
}
