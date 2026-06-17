package zstdpool

import (
	"context"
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
	opts    []zstd.EOption
	created atomic.Int64
}

// NewReclaiming builds a ReclaimingPool that hands out at most maxConcurrent
// encoders concurrently. Idle encoders are reclaimable by the GC.
func NewReclaiming(maxConcurrent int, cfg Config) *ReclaimingPool {
	maxConcurrent = max(maxConcurrent, 1)
	return &ReclaimingPool{
		sem:  make(chan struct{}, maxConcurrent),
		opts: cfg.options(),
	}
}

// NewReclaimingBudgeted sizes a ReclaimingPool from a memory budget, like
// NewBudgeted. The budget bounds the worst case (sustained load with no GC
// drain); under lighter load the resident footprint is lower because idle
// encoders are reclaimed. Returns the pool and the chosen cap.
func NewReclaimingBudgeted(budgetBytes int64, cfg Config) (*ReclaimingPool, int) {
	n := capForBudget(budgetBytes, cfg)
	return NewReclaiming(n, cfg), n
}

// GetContext blocks until a slot is free or ctx is done, returning ctx.Err() if
// the context is cancelled or its deadline passes while waiting. On success it
// returns a ready encoder, reusing an idle one from the sync.Pool or building
// one. Pair every successful GetContext with exactly one Put.
func (p *ReclaimingPool) GetContext(ctx context.Context) (*zstd.Encoder, error) {
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if v := p.pool.Get(); v != nil {
		return v.(*zstd.Encoder), nil
	}
	enc, err := zstd.NewWriter(nil, p.opts...)
	if err != nil {
		<-p.sem // release the slot we took before failing
		return nil, err
	}
	p.created.Add(1)
	return enc, nil
}

// Get is GetContext with a background context: it blocks until a slot is free.
// Prefer GetContext on a request path so a waiting caller can be cancelled.
func (p *ReclaimingPool) Get() *zstd.Encoder {
	enc, err := p.GetContext(context.Background())
	if err != nil {
		panic(err) // background never cancels; only a construction error reaches here
	}
	return enc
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
