// Package zstdpool provides a memory-bounded pool of zstd encoders.
//
// It exists to make two properties true and provable for a service that
// compresses many blobs concurrently (e.g. an RBE endpoint reading from CAS
// and zstd-encoding to the client):
//
//  1. Bounded concurrency. Get blocks once maxConcurrent encoders are checked
//     out, so a request burst can never grow the live-encoder count past the
//     cap. An unbounded sync.Pool of encoders under a 4096-goroutine burst
//     reached ~60 GB of heap in the companion microbench; the admission cap is
//     the guard against that. See TestPoolBoundsEncoderCount and
//     TestUnboundedPoolIsNotBounded.
//
//  2. Bounded per-encoder retention. A klauspost zstd encoder keeps its history
//     buffer capped at ~2x the window size and slides it, rather than growing
//     it without bound, so an encoder that compresses a 512 MiB blob retains
//     the same window-sized buffer as one that compressed 1 MiB. See
//     TestHistIsWindowCappedNotBlobCapped.
//
// Worst-case retained heap is therefore maxConcurrent * Config.PerEncoderBytes,
// which is the quantity NewBudgeted inverts: give it a memory budget, it sizes
// the pool to stay within it.
package zstdpool

import (
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

// Config selects the encoder behaviour and, with it, the per-encoder memory
// footprint that the budget math is derived from. Concurrency is always forced
// to 1 per encoder: each checkout already owns a dedicated encoder, so the
// encoder's internal block fan-out would only multiply memory for no throughput
// gain (EncodeAll never spawns goroutines; conc>1 streaming does).
type Config struct {
	// Level is the compression level. It sets the fixed hash-table footprint
	// (SpeedDefault ~1.25 MiB, SpeedFastest ~256 KiB, SpeedBetterCompression
	// ~21 MiB, SpeedBestCompression ~51 MiB per encoder).
	Level zstd.EncoderLevel

	// WindowBytes caps the back-reference distance and, with it, the history
	// buffer (~2x this value). 0 means the library default (8 MiB for
	// SpeedDefault), which retains ~16 MiB of history per encoder once an
	// encoder has seen a multi-block (>128 KiB) blob. A power of two; values
	// below MinWindowSize are rejected by the library at construction.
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

// blockEncOverhead covers the block encoder's literal/sequence/output buffers
// and struct overhead, measured at ~0.5 MiB above table+history across all
// windows (see TestWindowSizeDeterminesRetention). Rounded up to 1 MiB so the
// estimate stays an upper bound on measured retention.
const blockEncOverhead = 1 << 20

// PerEncoderBytes is the worst-case heap one encoder retains: the fixed hash
// tables (set by Level), the history buffer (~2x window, with the library's
// 1 MiB floor for the non-lowMem path), and the block encoder's buffer
// overhead. It is a deliberate upper estimate so a budget derived from it is
// safe; the retention tests confirm measured retention lands at or below this.
func (c Config) PerEncoderBytes() int64 {
	window := int64(c.WindowBytes)
	if window == 0 {
		window = 8 << 20 // library default for SpeedDefault
	}
	hist := max(2*window, 1<<20) // ensureHist floor, non-lowMem path
	return tableBytes(c.Level) + hist + blockEncOverhead
}

// tableBytes is the fixed per-encoder hash-table footprint by level, measured
// empirically (SpeedFastest ~256 KiB, SpeedDefault ~1.25 MiB,
// SpeedBetterCompression ~21 MiB, SpeedBestCompression ~51 MiB).
func tableBytes(level zstd.EncoderLevel) int64 {
	switch level {
	case zstd.SpeedFastest:
		return 256 << 10
	case zstd.SpeedDefault:
		return 1280 << 10
	case zstd.SpeedBetterCompression:
		return 21 << 20
	case zstd.SpeedBestCompression:
		return 51 << 20
	default:
		return 1280 << 10
	}
}

// EncoderPool is the shared interface of the two bounded-pool variants so they
// can be benchmarked and tested interchangeably: Pool (retains idle encoders for
// the pool's lifetime) and ReclaimingPool (lets idle encoders fall out at GC).
type EncoderPool interface {
	Get() *zstd.Encoder
	Put(*zstd.Encoder)
	EncodeAll(src, dst []byte) []byte
	Created() int64
}

// capForBudget converts a memory budget into a concurrency cap, floored at 1 so
// a budget smaller than one encoder still yields a usable (serialising) pool.
func capForBudget(budgetBytes int64, cfg Config) int {
	return max(int(budgetBytes/cfg.PerEncoderBytes()), 1)
}

// Pool is a memory-bounded pool of zstd encoders that holds idle encoders in a
// buffered channel. The sem channel is the admission cap (at most cap(sem)
// encoders checked out at once); idle holds returned encoders for reuse. Because
// idle and sem share the same capacity, idle never overflows and at most cap(sem)
// encoders ever exist.
//
// Idle encoders are held by a channel, so they are NOT released between bursts:
// the pool's resident footprint stays at its high-water mark (up to the cap) for
// the pool's lifetime. This keeps encoders warm (no re-grown history, no
// re-construction churn) at the cost of not giving memory back when quiet. Use
// ReclaimingPool instead when traffic is bursty and releasing idle memory at GC
// matters more than staying warm.
type Pool struct {
	sem     chan struct{}
	idle    chan *zstd.Encoder
	opts    []zstd.EOption
	created atomic.Int64
}

// New builds a pool that hands out at most maxConcurrent encoders concurrently.
// Encoders are created lazily on demand (up to the cap) and reused thereafter.
func New(maxConcurrent int, cfg Config) *Pool {
	maxConcurrent = max(maxConcurrent, 1)
	return &Pool{
		sem:  make(chan struct{}, maxConcurrent),
		idle: make(chan *zstd.Encoder, maxConcurrent),
		opts: cfg.options(),
	}
}

// NewBudgeted sizes the pool so that worst-case retained heap
// (maxConcurrent * cfg.PerEncoderBytes) stays within budgetBytes. It returns the
// pool and the chosen cap so the caller can log what the budget bought. The cap
// is floored at 1: a budget smaller than one encoder still yields a usable
// (serialising) pool rather than a panic.
func NewBudgeted(budgetBytes int64, cfg Config) (*Pool, int) {
	n := capForBudget(budgetBytes, cfg)
	return New(n, cfg), n
}

// Get blocks until an encoder slot is free (this is the admission control),
// then returns a ready encoder, reusing an idle one when available. For
// EncodeAll, use the returned encoder directly. For streaming, call
// enc.Reset(w) first. Pair every Get with exactly one Put.
func (p *Pool) Get() *zstd.Encoder {
	p.sem <- struct{}{}
	select {
	case enc := <-p.idle:
		return enc
	default:
		enc, err := zstd.NewWriter(nil, p.opts...)
		if err != nil {
			// Options are validated here; a bad option is a programming error,
			// not a runtime condition. Release the slot before failing.
			<-p.sem
			panic(err)
		}
		p.created.Add(1)
		return enc
	}
}

// Put returns enc to the pool and releases its slot. Do not use enc after Put.
func (p *Pool) Put(enc *zstd.Encoder) {
	if enc != nil {
		select {
		case p.idle <- enc:
		default:
			// Unreachable while every Get is paired with one Put (idle cap ==
			// sem cap). Drop rather than block if the invariant is ever broken.
		}
	}
	<-p.sem
}

// EncodeAll compresses src with a pooled encoder, appending to dst and handling
// Get/Put. This is the common path for in-memory blobs.
func (p *Pool) EncodeAll(src, dst []byte) []byte {
	enc := p.Get()
	defer p.Put(enc)
	return enc.EncodeAll(src, dst)
}

// Created reports how many encoders the pool has ever constructed. Under a load
// burst it stays at or below the concurrency cap, which is the bound proof.
func (p *Pool) Created() int64 { return p.created.Load() }
