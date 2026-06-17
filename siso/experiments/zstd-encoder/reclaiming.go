package zstdpool

import (
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

// ReclaimingPool is the GC-releasing variant of Pool. A counting semaphore caps
// concurrency exactly as Pool does (at most cap(sem) encoders checked out at
// once, so a burst cannot grow live encoders without bound), but idle encoders
// are stored in a sync.Pool instead of a buffered channel. The runtime clears a
// sync.Pool across GC cycles, so during quiet periods the idle encoders are
// reclaimed and the memory is handed back.
//
// The trade against Pool: once a GC has drained the sync.Pool, the next burst
// re-constructs encoders and re-grows their history from scratch (the allocation
// churn that pooling removes returns for that re-warm). Prefer ReclaimingPool
// when traffic is bursty with idle valleys and giving memory back matters;
// prefer Pool when traffic is steady and a warm, predictable resident footprint
// is wanted.
type ReclaimingPool struct {
	sem     chan struct{}
	pool    sync.Pool
	created atomic.Int64
}

// NewReclaiming builds a ReclaimingPool that hands out at most maxConcurrent
// encoders concurrently. Idle encoders are reclaimable by the GC.
func NewReclaiming(maxConcurrent int, cfg Config) *ReclaimingPool {
	maxConcurrent = max(maxConcurrent, 1)
	opts := cfg.options()
	p := &ReclaimingPool{sem: make(chan struct{}, maxConcurrent)}
	p.pool.New = func() any {
		enc, err := zstd.NewWriter(nil, opts...)
		if err != nil {
			// Options are validated here; a bad option is a programming error.
			panic(err)
		}
		p.created.Add(1)
		return enc
	}
	return p
}

// NewReclaimingBudgeted sizes a ReclaimingPool from a memory budget, like
// NewBudgeted. The budget bounds the worst case (sustained load with no GC
// drain); under lighter load the resident footprint is lower because idle
// encoders are reclaimed. Returns the pool and the chosen cap.
func NewReclaimingBudgeted(budgetBytes int64, cfg Config) (*ReclaimingPool, int) {
	n := capForBudget(budgetBytes, cfg)
	return NewReclaiming(n, cfg), n
}

// Get blocks until a slot is free (the admission control), then returns a ready
// encoder, reusing an idle one from the sync.Pool or building one. For EncodeAll
// use it directly; for streaming call enc.Reset(w) first. Pair every Get with
// exactly one Put.
func (p *ReclaimingPool) Get() *zstd.Encoder {
	p.sem <- struct{}{}
	return p.pool.Get().(*zstd.Encoder)
}

// Put returns enc to the pool and releases its slot. Do not use enc after Put.
func (p *ReclaimingPool) Put(enc *zstd.Encoder) {
	if enc != nil {
		p.pool.Put(enc)
	}
	<-p.sem
}

// EncodeAll compresses src with a pooled encoder, appending to dst and handling
// Get/Put.
func (p *ReclaimingPool) EncodeAll(src, dst []byte) []byte {
	enc := p.Get()
	defer p.Put(enc)
	return enc.EncodeAll(src, dst)
}

// Created reports how many encoders have been constructed. Unlike Pool this can
// exceed the cap over the pool's lifetime: after a GC drains the sync.Pool,
// fresh encoders are built on the next burst.
func (p *ReclaimingPool) Created() int64 { return p.created.Load() }
