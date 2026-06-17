// Package zstdpool provides a memory-bounded pool of klauspost/compress zstd
// encoders for a service that compresses many blobs concurrently (for example an
// RBE endpoint reading blobs from CAS and zstd-encoding them to the client).
//
// Building a fresh encoder per blob is expensive: it allocates hash tables and
// grows a history buffer on every call, which dominates allocation and GC time
// under load. Pooling amortises that away. Over a plain sync.Pool the pool adds
// two guarantees:
//
//  1. Bounded concurrency. Get and GetContext block once maxConcurrent encoders
//     are checked out, so a request burst cannot grow the live-encoder count (and
//     its memory) without bound.
//
//  2. Bounded per-encoder memory. With encoder concurrency 1 and a bounded
//     window, each encoder retains a known, small footprint: its history buffer
//     is capped at about 2x the window and slid, not grown, so an encoder that
//     compresses a 512 MiB blob retains no more than one that compressed 1 MiB.
//
// Worst-case retained heap is therefore about maxConcurrent *
// Config.EstimatedEncoderBytes, which NewBudgeted inverts: give it a memory
// budget and it sizes the pool to stay within it.
//
// Two variants share the EncoderPool interface: Pool keeps idle encoders for the
// pool's lifetime (always warm, steady footprint); ReclaimingPool lets idle
// encoders fall out at GC (returns memory in idle valleys, re-warms on the next
// burst). See the package examples for production wiring.
package zstdpool

import (
	"context"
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

	// tableOverheadBytes is a ballpark allowance for the hash tables and block
	// buffers of a fast-level encoder (SpeedFastest ~0.25 MiB, SpeedDefault
	// ~1.25 MiB); it over-covers both. The high-compression levels allocate far
	// larger tables and are poor pooling candidates, so they are not modelled.
	tableOverheadBytes = 2 << 20
)

// EstimatedEncoderBytes is a ballpark of the heap one encoder retains once it has
// compressed a multi-block (>128 KiB) blob: the sliding history buffer (about 2x
// the window) plus an allowance for hash tables and block buffers. It is an
// estimate, not exact, which is all a pool budget needs; it rounds up so a budget
// derived from it does not under-provision. It assumes a fast level
// (SpeedDefault/SpeedFastest), the only levels worth pooling.
func (c Config) EstimatedEncoderBytes() int64 {
	window := int64(c.WindowBytes)
	if window == 0 {
		window = defaultWindowBytes
	}
	history := max(historyFactor*window, minHistoryBytes)
	return history + tableOverheadBytes
}

// EncoderPool is the shared interface of the two pool variants so callers and
// tests can use them interchangeably: Pool (retains idle encoders for the pool's
// lifetime) and ReclaimingPool (lets idle encoders fall out at GC).
type EncoderPool interface {
	Get() *zstd.Encoder
	GetContext(ctx context.Context) (*zstd.Encoder, error)
	Put(*zstd.Encoder)
	EncodeAll(src, dst []byte) []byte
	Created() int64
}

// capForBudget converts a memory budget into a concurrency cap, floored at 1 so
// a budget smaller than one encoder still yields a usable (serialising) pool.
func capForBudget(budgetBytes int64, cfg Config) int {
	return max(int(budgetBytes/cfg.EstimatedEncoderBytes()), 1)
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

// NewBudgeted sizes the pool so that worst-case retained heap (about
// maxConcurrent * cfg.EstimatedEncoderBytes) stays within budgetBytes. It returns
// the pool and the chosen cap so the caller can log what the budget bought. The
// cap is floored at 1: a budget smaller than one encoder still yields a usable
// (serialising) pool rather than a panic.
func NewBudgeted(budgetBytes int64, cfg Config) (*Pool, int) {
	n := capForBudget(budgetBytes, cfg)
	return New(n, cfg), n
}

// GetContext blocks until an encoder slot is free or ctx is done, returning
// ctx.Err() if the context is cancelled or its deadline passes while waiting.
// This is the admission control: under a burst, callers shed load through ctx
// rather than the pool growing without bound. On success the returned encoder is
// reusing an idle one when available; pair it with exactly one Put. For
// EncodeAll use the encoder directly; for streaming call enc.Reset(w) first.
func (p *Pool) GetContext(ctx context.Context) (*zstd.Encoder, error) {
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case enc := <-p.idle:
		return enc, nil
	default:
		enc, err := zstd.NewWriter(nil, p.opts...)
		if err != nil {
			<-p.sem // release the slot we took before failing
			return nil, err
		}
		p.created.Add(1)
		return enc, nil
	}
}

// Get is GetContext with a background context: it blocks until a slot is free.
// Prefer GetContext on a request path so a waiting caller can be cancelled.
func (p *Pool) Get() *zstd.Encoder {
	enc, err := p.GetContext(context.Background())
	if err != nil {
		// A background context never cancels, so only a construction error (a bad
		// option, a programming error) can reach here.
		panic(err)
	}
	return enc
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

// Created reports how many encoders the pool has ever constructed; under load it
// stays at or below the concurrency cap. Useful as a metric.
func (p *Pool) Created() int64 { return p.created.Load() }
