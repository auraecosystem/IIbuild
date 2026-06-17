// Package zstdpool provides a reuse pool of klauspost/compress zstd encoders for
// a service that compresses many blobs concurrently (for example an RBE endpoint
// reading blobs from CAS and zstd-encoding them to the client).
//
// Building a fresh encoder per blob is expensive: it allocates hash tables and
// grows a history buffer on every call, which dominates allocation and GC time
// under load. The pool reuses encoders so the common case allocates nothing.
//
// It combines three mechanisms:
//
//   - A token cap (size N) bounds the warm working set: at most N encoders are
//     pooled and reused, so retained memory is bounded by N regardless of load.
//   - A sync.Pool holds those encoders for reuse and lets the runtime reclaim
//     idle ones across GC cycles, so the footprint shrinks during quiet valleys
//     instead of staying pinned at its high-water mark.
//   - An ad-hoc fallback: when all N tokens are in use, Get does not block and
//     does not grow the warm set. It builds a transient encoder, used once and
//     dropped, so a spike costs a construction but no lasting memory.
//
// The result: churn is removed in the common case (reuse), latency stays flat
// (no blocking; ad-hoc absorbs spikes), retained memory is bounded by N and
// released in valleys, and peak memory under a burst is the concurrent in-flight
// count, the same as building a fresh encoder per blob. Created, Reused and AdHoc
// expose the rates; a high AdHoc rate means N is too small for the load.
//
// With encoder concurrency 1 and a bounded window each encoder retains a known,
// small footprint (history capped at about 2x the window and slid, not grown);
// EstimatedEncoderBytes reports it, and NewBudgeted sizes N from a memory budget.
// See the package examples for production wiring.
package zstdpool

import (
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

// Config selects the encoder behaviour the pool builds each encoder with.
// Concurrency is always forced to 1 per encoder: each checkout already owns a
// dedicated encoder, so the encoder's internal block fan-out would only multiply
// memory for no throughput gain (EncodeAll never spawns goroutines; conc>1
// streaming does).
type Config struct {
	// Level is the compression level. SpeedDefault or SpeedFastest are the sane
	// choices for a pool; the high-compression levels allocate much larger hash
	// tables and compress several times slower.
	Level zstd.EncoderLevel

	// WindowBytes caps the back-reference distance and, with it, the history
	// buffer the encoder retains (about 2x this value). 0 means the library
	// default (8 MiB for SpeedDefault). Must be a power of two; values below the
	// library minimum are rejected at construction.
	WindowBytes int
}

func (c Config) options() []zstd.EOption {
	opts := []zstd.EOption{
		zstd.WithEncoderLevel(c.Level),
		zstd.WithEncoderConcurrency(1),
	}
	if c.WindowBytes > 0 {
		opts = append(opts, zstd.WithWindowSize(c.WindowBytes))
	}
	return opts
}

const (
	// defaultWindowBytes is klauspost's default window for SpeedDefault, used when
	// Config.WindowBytes is 0.
	defaultWindowBytes = 8 << 20

	// historyFactor approximates the retained sliding history as a multiple of the
	// window: klauspost keeps roughly the window plus a block on each side, ~2x.
	historyFactor = 2

	// minHistoryBytes is the library's floor for the history buffer.
	minHistoryBytes = 1 << 20
)

// tableAllowance is the fixed footprint (hash tables and block buffers) an encoder
// of the given level retains, independent of the window. Measured at encoder
// concurrency 1 (the pool's setting) it is deterministic (sd=0 over 50 reps) and
// constant across windows: Fastest 0.57, Default 1.57, Better 4.39, Best 34.32
// MiB. The returned values round those up for a small safety margin. The tables
// grow steeply with level, so the budget math must vary with it or it would
// over-provision the high-compression levels.
func tableAllowance(level zstd.EncoderLevel) int64 {
	switch level {
	case zstd.SpeedBetterCompression:
		return 5 << 20 // measured 4.39 MiB
	case zstd.SpeedBestCompression:
		return 36 << 20 // measured 34.32 MiB
	default: // SpeedFastest 0.57 MiB, SpeedDefault 1.57 MiB
		return 2 << 20
	}
}

// EstimatedEncoderBytes is the heap one encoder retains once it has compressed a
// multi-block (>128 KiB) blob: the sliding history buffer (max(2x window, 1 MiB))
// plus the level's fixed table allowance. Retained heap follows this model
// exactly (measured deterministic, sd=0 over 50 reps); the table allowance rounds
// up, so this is a tight upper bound. It is correct for every level, so
// NewBudgeted sizes the warm set safely at any level.
func (c Config) EstimatedEncoderBytes() int64 {
	window := int64(c.WindowBytes)
	if window == 0 {
		window = defaultWindowBytes
	}
	history := max(historyFactor*window, minHistoryBytes)
	return history + tableAllowance(c.Level)
}

// Pool is a reuse pool of zstd encoders. A token channel of size N caps the warm
// working set; a sync.Pool holds those encoders for reuse and releases idle ones
// at GC. When all tokens are taken, Get builds a transient ad-hoc encoder instead
// of blocking, so retained memory stays bounded by N while latency stays flat.
//
// A Pool is safe for concurrent use and must not be copied after first use.
type Pool struct {
	sem     chan struct{}
	pool    sync.Pool
	opts    []zstd.EOption
	created atomic.Int64
	reused  atomic.Int64
	adhoc   atomic.Int64
}

// New builds a pool whose warm set holds up to maxPooled encoders. Size it to
// your typical concurrency: large enough that most Gets hold a token (and reuse),
// small enough that the warm footprint (maxPooled * Config.EstimatedEncoderBytes)
// is affordable. Spikes past maxPooled are served by ad-hoc encoders.
func New(maxPooled int, cfg Config) *Pool {
	maxPooled = max(maxPooled, 1)
	return &Pool{
		sem:  make(chan struct{}, maxPooled),
		opts: cfg.options(),
	}
}

// NewBudgeted sizes the warm set so its retained memory
// (maxPooled * cfg.EstimatedEncoderBytes) stays within budgetBytes, returning the
// pool and the chosen maxPooled. Spikes past it are served by ad-hoc encoders
// that are dropped after use, so the budget bounds the steady footprint, not the
// transient peak.
func NewBudgeted(budgetBytes int64, cfg Config) (*Pool, int) {
	n := max(int(budgetBytes/cfg.EstimatedEncoderBytes()), 1)
	return New(n, cfg), n
}

// Get returns an encoder and whether it is pooled. If a token is free it reuses a
// pooled encoder (or builds one), and pooled is true: Put returns it to the warm
// set. If all tokens are in use it builds a transient ad-hoc encoder, and pooled
// is false: Put drops it. Get never blocks. For EncodeAll use the encoder
// directly; for streaming call enc.Reset(w) first. Pair every Get with one Put
// passing the same bool.
func (p *Pool) Get() (enc *zstd.Encoder, pooled bool) {
	select {
	case p.sem <- struct{}{}:
		if v := p.pool.Get(); v != nil {
			p.reused.Add(1)
			return v.(*zstd.Encoder), true
		}
		p.created.Add(1)
		return p.newEncoder(), true
	default:
		p.adhoc.Add(1)
		return p.newEncoder(), false
	}
}

// Put returns a pooled encoder to the warm set and releases its token, or drops
// an ad-hoc one for the GC to reclaim. Pass the bool Get returned. Do not use enc
// after Put.
func (p *Pool) Put(enc *zstd.Encoder, pooled bool) {
	if enc == nil {
		return
	}
	if pooled {
		p.pool.Put(enc)
		<-p.sem
	}
	// ad-hoc encoders are dropped; the GC reclaims them.
}

func (p *Pool) newEncoder() *zstd.Encoder {
	enc, err := zstd.NewWriter(nil, p.opts...)
	if err != nil {
		// Options are validated here; a bad option is a programming error.
		panic(err)
	}
	return enc
}

// EncodeAll compresses src with a pooled encoder, appending to dst and handling
// Get/Put. This is the common path for in-memory blobs.
func (p *Pool) EncodeAll(src, dst []byte) []byte {
	enc, pooled := p.Get()
	defer p.Put(enc, pooled)
	return enc.EncodeAll(src, dst)
}

// Created reports how many pooled encoders the pool has built (warm-set misses),
// Reused how many Gets it served from the warm set (hits), and AdHoc how many
// transient encoders it built because all tokens were in use. A high AdHoc rate
// means the warm set is too small for the load and maxPooled should grow.
func (p *Pool) Created() int64 { return p.created.Load() }

// Reused reports how many Gets were served from the warm set. See Created.
func (p *Pool) Reused() int64 { return p.reused.Load() }

// AdHoc reports how many transient encoders were built under token exhaustion.
// See Created.
func (p *Pool) AdHoc() int64 { return p.adhoc.Load() }
