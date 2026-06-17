// Package zstdpool provides a warm reuse cache for klauspost/compress zstd
// encoders, for a service that compresses many blobs concurrently (for example
// an RBE endpoint reading blobs from CAS and zstd-encoding them to the client).
//
// Building a fresh encoder per blob is expensive: it allocates hash tables and
// grows a history buffer on every call, which dominates allocation and GC time
// under load. The pool reuses encoders so the common case allocates nothing.
//
// It is intentionally not an admission limiter. Get never blocks and never
// fails: if a warm encoder is cached it is reused, otherwise one is built on the
// spot. Put returns an encoder to the cache, or drops it if the cache is full.
// The properties that follow:
//
//   - Latency: Get never waits, so a request is never queued behind the pool.
//   - Churn: the only constructions are cache misses, so a cache sized to the
//     typical concurrency removes nearly all of it. Created and Reused expose the
//     rate to tune against.
//   - Retained memory: bounded by the cache size; encoders returned beyond it are
//     dropped on Put and reclaimed by the GC.
//   - Peak memory: bounded by the actual concurrent in-flight count, the same as
//     building a fresh encoder per blob, so the pool never regresses peak memory
//     while removing the churn.
//
// With encoder concurrency 1 and a bounded window each encoder retains a known,
// small footprint (its history is capped at about 2x the window and slid, not
// grown), so size the cache to your typical concurrency and let misses absorb
// spikes. See the package examples for production wiring.
package zstdpool

import (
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
// estimate, not exact, which is all cache sizing needs; it rounds up. It assumes
// a fast level (SpeedDefault/SpeedFastest), the only levels worth pooling.
func (c Config) EstimatedEncoderBytes() int64 {
	window := int64(c.WindowBytes)
	if window == 0 {
		window = defaultWindowBytes
	}
	history := max(historyFactor*window, minHistoryBytes)
	return history + tableOverheadBytes
}

// Pool is a warm reuse cache of zstd encoders. Idle encoders are held in a
// buffered channel of capacity cacheSize: Get reuses one if present and builds
// one otherwise, and Put caches a returned encoder or drops it if the cache is
// full. Retained memory is therefore bounded by cacheSize regardless of load.
//
// A Pool is safe for concurrent use and must not be copied after first use.
type Pool struct {
	idle    chan *zstd.Encoder
	opts    []zstd.EOption
	created atomic.Int64
	reused  atomic.Int64
}

// New builds a pool whose warm cache holds up to cacheSize idle encoders. Size it
// to your typical concurrency: large enough that most Gets hit the cache, small
// enough that the idle footprint (cacheSize * Config.EstimatedEncoderBytes) is
// affordable. Spikes above cacheSize are served by ad-hoc encoders that are
// dropped after use, so they cost a construction but no lasting memory.
func New(cacheSize int, cfg Config) *Pool {
	cacheSize = max(cacheSize, 1)
	return &Pool{
		idle: make(chan *zstd.Encoder, cacheSize),
		opts: cfg.options(),
	}
}

// NewBudgeted sizes the warm cache so its retained memory
// (cacheSize * cfg.EstimatedEncoderBytes) stays within budgetBytes, returning the
// pool and the chosen cacheSize. Use it to bound the idle footprint; if your
// typical concurrency is smaller than the budget allows, prefer New with that
// concurrency so you do not hold more warm encoders than you reuse.
func NewBudgeted(budgetBytes int64, cfg Config) (*Pool, int) {
	n := max(int(budgetBytes/cfg.EstimatedEncoderBytes()), 1)
	return New(n, cfg), n
}

// Get returns a warm encoder if one is cached, otherwise builds one. It never
// blocks and never fails. For EncodeAll use the encoder directly; for streaming
// call enc.Reset(w) first. Pair every Get with exactly one Put.
func (p *Pool) Get() *zstd.Encoder {
	select {
	case enc := <-p.idle:
		p.reused.Add(1)
		return enc
	default:
		enc, err := zstd.NewWriter(nil, p.opts...)
		if err != nil {
			// Options are validated here; a bad option is a programming error.
			panic(err)
		}
		p.created.Add(1)
		return enc
	}
}

// Put returns enc to the warm cache, or drops it (for the GC to reclaim) if the
// cache is full. Do not use enc after Put.
func (p *Pool) Put(enc *zstd.Encoder) {
	if enc == nil {
		return
	}
	select {
	case p.idle <- enc:
	default: // cache full: drop it
	}
}

// EncodeAll compresses src with a pooled encoder, appending to dst and handling
// Get/Put. This is the common path for in-memory blobs.
func (p *Pool) EncodeAll(src, dst []byte) []byte {
	enc := p.Get()
	defer p.Put(enc)
	return enc.EncodeAll(src, dst)
}

// Created reports how many encoders the pool has built (cache misses); Reused
// reports how many Gets the cache served (hits). Their ratio is the churn signal:
// a high Created rate relative to Reused means the cache is too small for the load
// and should grow.
func (p *Pool) Created() int64 { return p.created.Load() }

// Reused reports how many Gets were served from the warm cache. See Created.
func (p *Pool) Reused() int64 { return p.reused.Load() }
