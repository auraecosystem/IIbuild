// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package casbench benchmarks CAS BatchReadBlobs throughput and latency
// against a reapi backend, decoupled from any siso build. Two modes:
//
//	seed: upload a reproducible corpus of synthetic blobs. Writes
//	      `<hash>/<size>` lines to the corpus file.
//	read: randomly sample the corpus and issue BatchReadBlobs with
//	      configurable concurrency and batch shape. Emits per-RPC
//	      CSV and a summary of p50/p90/p99 latency plus aggregate
//	      MB/s.
//
// Intended for answering questions like:
//   - Where does per-RPC latency cliff as concurrency rises?
//   - Does connection pool size move aggregate MB/s?
//   - Does batch byte size trade off against RPC count on this server?
//
// The seed salt is deterministic so a corpus file is reusable; once a
// salt is uploaded, re-running seed with the same parameters becomes a
// no-op thanks to FindMissingBlobs.
package casbench

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/subcommands"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/latencylb"
	"go.chromium.org/build/siso/signals"
)

const usage = `casbench benchmarks CAS BatchReadBlobs latency and throughput.

 Seed a corpus (once):
   $ siso casbench -mode=seed [flags]

 Run a read sweep:
   $ siso casbench -mode=read [flags]

Typical workflow:

   # seed a 10k-blob, 300 KB/blob corpus (about 3 GB)
   $ siso casbench -mode=seed -corpus /tmp/corpus-300k.txt \
          -seed_blob_size=300000 -seed_blob_count=10000

   # measure 2-digest BatchReadBlobs at 64-way concurrency
   $ siso casbench -mode=read -corpus /tmp/corpus-300k.txt \
          -concurrency=64 -batch_digests=2 -iterations=5000 \
          -csv /tmp/cas-2digest-c64.csv -label "2d-c64"
`

// Cmd returns the Command for the casbench subcommand.
func Cmd(authOpts cred.Options) *Command {
	return &Command{authOpts: authOpts}
}

// Command implements the casbench subcommand.
type Command struct {
	flags    *flag.FlagSet
	authOpts cred.Options

	projectID string
	reopt     *reapi.Option

	mode   string
	corpus string

	// seed mode
	seedBlobSize  int64
	seedBlobCount int
	seedSalt      string
	seedParallel  int

	// read mode
	concurrency    int
	batchDigests   int
	iterations     int
	warmup         int
	perRPCTimeout  time.Duration
	csvPath        string
	label          string
	randomSeed     int64
	stopOnError    bool
	dedupInBatch   bool

	attempts *attemptCounter
}

func (*Command) Name() string     { return "casbench" }
func (*Command) Synopsis() string { return "benchmark CAS BatchReadBlobs throughput and latency" }
func (*Command) Usage() string    { return usage }

func (c *Command) SetFlags(fs *flag.FlagSet) {
	fs.StringVar(&c.projectID, "project", os.Getenv("SISO_PROJECT"), "cloud project ID (same semantics as other siso commands)")
	c.reopt = new(reapi.Option)
	c.reopt.RegisterFlags(fs, reapi.Envs("REAPI"))

	fs.StringVar(&c.mode, "mode", "read", "operation mode: seed | read")
	fs.StringVar(&c.corpus, "corpus", "", "path to corpus file (lines: `<hash>/<size>`). Written in seed mode, read in read mode.")

	fs.Int64Var(&c.seedBlobSize, "seed_blob_size", 300000, "blob size in bytes for seed mode")
	fs.IntVar(&c.seedBlobCount, "seed_blob_count", 10000, "number of blobs to seed")
	fs.StringVar(&c.seedSalt, "seed_salt", "casbench-v1", "deterministic salt for blob content generation. Reuse to avoid re-uploading.")
	fs.IntVar(&c.seedParallel, "seed_parallel", 8, "parallel BatchUpdateBlobs RPCs during seed")

	fs.IntVar(&c.concurrency, "concurrency", 64, "number of concurrent in-flight BatchReadBlobs RPCs (read mode)")
	fs.IntVar(&c.batchDigests, "batch_digests", 2, "digests per BatchReadBlobs RPC (read mode)")
	fs.IntVar(&c.iterations, "iterations", 5000, "total measured RPCs to issue (read mode)")
	fs.IntVar(&c.warmup, "warmup", 200, "warmup RPCs before measurement begins (read mode)")
	fs.DurationVar(&c.perRPCTimeout, "per_rpc_timeout", 120*time.Second, "per-RPC timeout; overrides service config for this tool")
	fs.StringVar(&c.csvPath, "csv", "", "write per-RPC CSV results to this path (read mode, optional)")
	fs.StringVar(&c.label, "label", "", "free-form label recorded in the summary output")
	fs.Int64Var(&c.randomSeed, "random_seed", 1, "PRNG seed for batch sampling; 0 uses time.Now()")
	fs.BoolVar(&c.stopOnError, "stop_on_error", false, "stop the benchmark on the first RPC error")
	fs.BoolVar(&c.dedupInBatch, "dedup_in_batch", false, "sample without replacement within a single batch (slightly slower at large batch_digests)")
}

func (c *Command) Execute(ctx context.Context, fs *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	c.flags = fs
	err := c.run(ctx)
	if err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			fmt.Fprintf(os.Stderr, "%v\n%s\n", err, usage)
			return subcommands.ExitUsageError
		default:
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return subcommands.ExitFailure
		}
	}
	return subcommands.ExitSuccess
}

func (c *Command) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer signals.HandleInterrupt(ctx, cancel)()

	if c.corpus == "" {
		return fmt.Errorf("-corpus is required: %w", flag.ErrHelp)
	}

	c.reopt.UpdateProjectID(c.projectID)
	if err := c.reopt.CheckValid(); err != nil {
		return fmt.Errorf("reapi option invalid: %w", err)
	}
	var credential cred.Cred
	if c.reopt.NeedCred() {
		var err error
		credential, err = cred.New(ctx, c.reopt.ServiceURI(), c.authOpts)
		if err != nil {
			return fmt.Errorf("cred: %w", err)
		}
	}
	ctx = reapi.NewContext(ctx, nil)
	// Attach a per-attempt stats handler so retries done by the gRPC
	// service-config policy become visible in the summary.
	attempts := newAttemptCounter()
	optCopy := *c.reopt
	optCopy.StatsHandler = attempts
	client, err := reapi.New(ctx, credential, optCopy)
	if err != nil {
		return fmt.Errorf("reapi.New: %w", err)
	}
	c.attempts = attempts
	if err := client.Init(ctx); err != nil {
		return fmt.Errorf("reapi.Init: %w", err)
	}
	defer client.Close()

	switch c.mode {
	case "seed":
		return c.runSeed(ctx, client)
	case "read":
		return c.runRead(ctx, client)
	default:
		return fmt.Errorf("unknown -mode %q (want seed or read): %w", c.mode, flag.ErrHelp)
	}
}

// -----------------------------------------------------------------------------
// Seed mode
// -----------------------------------------------------------------------------

func (c *Command) runSeed(ctx context.Context, client *reapi.Client) error {
	if c.seedBlobCount <= 0 {
		return fmt.Errorf("-seed_blob_count must be > 0")
	}
	if c.seedBlobSize <= 0 {
		return fmt.Errorf("-seed_blob_size must be > 0")
	}
	serverLimit := client.MaxBatchTotalSizeBytes()
	if c.seedBlobSize >= serverLimit {
		return fmt.Errorf("-seed_blob_size (%d) >= server batch limit (%d); use a smaller blob size or add ByteStream upload support", c.seedBlobSize, serverLimit)
	}

	fmt.Fprintf(os.Stderr, "casbench seed: salt=%q size=%d count=%d server_batch_limit=%d\n",
		c.seedSalt, c.seedBlobSize, c.seedBlobCount, serverLimit)

	// Pass 1: compute digests for all blobs (cheap with xorshift) without
	// holding content in memory. We'll regenerate content on demand during
	// upload of the missing subset.
	digests := make([]digest.Digest, c.seedBlobCount)
	for i := 0; i < c.seedBlobCount; i++ {
		buf := genBlobContent(c.seedSalt, i, int(c.seedBlobSize))
		digests[i] = digestOf(buf)
		if (i+1)%5000 == 0 {
			fmt.Fprintf(os.Stderr, "  hashed %d/%d\n", i+1, c.seedBlobCount)
		}
	}

	// Ask the server which digests it's missing.
	fmt.Fprintf(os.Stderr, "FindMissingBlobs on %d digests\n", len(digests))
	tFM := time.Now()
	missing, err := client.Missing(ctx, digests)
	if err != nil {
		return fmt.Errorf("FindMissingBlobs: %w", err)
	}
	missingSet := make(map[digest.Digest]struct{}, len(missing))
	for _, d := range missing {
		missingSet[d] = struct{}{}
	}
	fmt.Fprintf(os.Stderr, "FindMissingBlobs: %d/%d missing in %s\n", len(missing), len(digests), time.Since(tFM).Round(time.Millisecond))

	// Pass 2: upload missing blobs via BatchUpdateBlobs.
	if len(missing) > 0 {
		if err := c.uploadMissing(ctx, client, digests, missingSet, serverLimit); err != nil {
			return fmt.Errorf("uploadMissing: %w", err)
		}
	}

	// Write corpus file.
	f, err := os.Create(c.corpus)
	if err != nil {
		return fmt.Errorf("create corpus: %w", err)
	}
	w := f
	for _, d := range digests {
		fmt.Fprintf(w, "%s\n", d.String())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close corpus: %w", err)
	}
	fmt.Fprintf(os.Stderr, "wrote %d digests to %s\n", len(digests), c.corpus)
	return nil
}

func (c *Command) uploadMissing(ctx context.Context, client *reapi.Client, allDigests []digest.Digest, missing map[digest.Digest]struct{}, serverLimit int64) error {
	// Build a (index, digest) list for the missing blobs so we can
	// regenerate content deterministically from the index.
	type entry struct {
		idx int
		dig digest.Digest
	}
	todo := make([]entry, 0, len(missing))
	for i, d := range allDigests {
		if _, ok := missing[d]; ok {
			todo = append(todo, entry{i, d})
		}
	}

	// Chunk by server batch byte limit, with a 90% headroom to stay
	// under any framing overhead.
	chunkCap := int64(float64(serverLimit) * 0.9)
	chunks := make([][]entry, 0)
	var cur []entry
	var curBytes int64
	for _, e := range todo {
		if len(cur) > 0 && curBytes+e.dig.SizeBytes > chunkCap {
			chunks = append(chunks, cur)
			cur = nil
			curBytes = 0
		}
		cur = append(cur, e)
		curBytes += e.dig.SizeBytes
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}

	fmt.Fprintf(os.Stderr, "uploading %d blobs in %d BatchUpdateBlobs RPCs (parallel=%d)\n",
		len(todo), len(chunks), c.seedParallel)

	cas := client.CASClient()
	if cas == nil {
		return errors.New("CASClient is nil")
	}

	sem := make(chan struct{}, c.seedParallel)
	var wg sync.WaitGroup
	var uploaded atomic.Int64
	var failed atomic.Int64
	tUp := time.Now()
	var firstErr atomic.Pointer[error]

	for i, chunk := range chunks {
		sem <- struct{}{}
		wg.Add(1)
		go func(chunkIdx int, chunk []entry) {
			defer wg.Done()
			defer func() { <-sem }()

			reqs := make([]*rpb.BatchUpdateBlobsRequest_Request, len(chunk))
			for k, e := range chunk {
				buf := genBlobContent(c.seedSalt, e.idx, int(e.dig.SizeBytes))
				reqs[k] = &rpb.BatchUpdateBlobsRequest_Request{
					Digest: e.dig.Proto(),
					Data:   buf,
				}
			}
			sendMax := grpc.MaxCallSendMsgSize(int(serverLimit) + 1024*1024)
			recvMax := grpc.MaxCallRecvMsgSize(int(serverLimit) + 1024*1024)
			resp, err := cas.BatchUpdateBlobs(ctx, &rpb.BatchUpdateBlobsRequest{
				InstanceName: client.Instance(),
				Requests:     reqs,
			}, sendMax, recvMax)
			if err != nil {
				failed.Add(int64(len(chunk)))
				fmt.Fprintf(os.Stderr, "  chunk %d (%d blobs): %v\n", chunkIdx, len(chunk), err)
				if firstErr.Load() == nil {
					firstErr.Store(&err)
				}
				return
			}
			for _, r := range resp.Responses {
				if st := status.FromProto(r.GetStatus()); st.Code() != codes.OK {
					failed.Add(1)
					fmt.Fprintf(os.Stderr, "  blob %s/%d: %v\n", r.Digest.Hash, r.Digest.SizeBytes, st.Err())
					continue
				}
				uploaded.Add(1)
			}
			if (chunkIdx+1)%10 == 0 {
				fmt.Fprintf(os.Stderr, "  uploaded %d chunks\n", chunkIdx+1)
			}
		}(i, chunk)
	}
	wg.Wait()
	fmt.Fprintf(os.Stderr, "upload: uploaded=%d failed=%d in %s\n",
		uploaded.Load(), failed.Load(), time.Since(tUp).Round(time.Millisecond))
	if ep := firstErr.Load(); ep != nil {
		return *ep
	}
	return nil
}

// -----------------------------------------------------------------------------
// Read mode
// -----------------------------------------------------------------------------

type rpcResult struct {
	startNs    int64 // since benchmark start
	durNs      int64
	bytes      int64
	digests    int
	concurrent int32 // at RPC start
	errCode    codes.Code
	peerAddr   string // remote subchannel that served this RPC
}

func (c *Command) runRead(ctx context.Context, client *reapi.Client) error {
	if c.concurrency <= 0 || c.batchDigests <= 0 || c.iterations <= 0 {
		return fmt.Errorf("-concurrency, -batch_digests, -iterations must all be > 0")
	}
	corpus, err := loadCorpus(c.corpus)
	if err != nil {
		return fmt.Errorf("loadCorpus: %w", err)
	}
	if len(corpus) < c.batchDigests {
		return fmt.Errorf("corpus has %d digests, need at least -batch_digests=%d", len(corpus), c.batchDigests)
	}
	serverLimit := client.MaxBatchTotalSizeBytes()
	cas := client.CASClient()
	if cas == nil {
		return errors.New("CASClient is nil")
	}

	instance := client.Instance()
	connPool := client.ConnPool()
	recvMax := grpc.MaxCallRecvMsgSize(int(serverLimit) + 1024*1024)

	avgBlobBytes := int64(0)
	var totalBytes int64
	for _, d := range corpus {
		totalBytes += d.SizeBytes
	}
	if len(corpus) > 0 {
		avgBlobBytes = totalBytes / int64(len(corpus))
	}
	approxBatchBytes := avgBlobBytes * int64(c.batchDigests)

	fmt.Fprintf(os.Stderr, "casbench read: label=%q corpus=%d blobs, avg=%d B, total=%d MB\n",
		c.label, len(corpus), avgBlobBytes, totalBytes/1024/1024)
	fmt.Fprintf(os.Stderr, "  concurrency=%d batch_digests=%d (~%d KB/batch) iterations=%d warmup=%d\n",
		c.concurrency, c.batchDigests, approxBatchBytes/1024, c.iterations, c.warmup)
	fmt.Fprintf(os.Stderr, "  conn_pool=%d server_batch_limit=%d instance=%q\n",
		connPool, serverLimit, instance)

	// Warmup: serial, single-RPC. Populates server-side cache and warms
	// up gRPC connections without biasing concurrency counters.
	if c.warmup > 0 {
		warmupRng := newRNG(c.randomSeed ^ 0xdeadbeef)
		fmt.Fprintf(os.Stderr, "warmup: %d RPCs...\n", c.warmup)
		tW := time.Now()
		for i := 0; i < c.warmup; i++ {
			batch := sampleBatch(corpus, c.batchDigests, warmupRng, c.dedupInBatch)
			req := &rpb.BatchReadBlobsRequest{
				InstanceName: instance,
				Digests:      batch,
			}
			rctx, cancel := context.WithTimeout(ctx, c.perRPCTimeout)
			_, err := cas.BatchReadBlobs(rctx, req, recvMax)
			cancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "  warmup %d: %v\n", i, err)
				if c.stopOnError {
					return fmt.Errorf("warmup RPC failed: %w", err)
				}
			}
		}
		fmt.Fprintf(os.Stderr, "warmup done in %s\n", time.Since(tW).Round(time.Millisecond))
	}

	// Measurement.
	results := make([]rpcResult, 0, c.iterations)
	var resultsMu sync.Mutex
	var inflight atomic.Int32
	var issued atomic.Int64
	var stopFlag atomic.Bool
	var stopErr atomic.Pointer[error]

	benchStart := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < c.concurrency; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			rng := newRNG(c.randomSeed + int64(workerID+1))
			for {
				if stopFlag.Load() {
					return
				}
				seq := issued.Add(1)
				if seq > int64(c.iterations) {
					return
				}
				batch := sampleBatch(corpus, c.batchDigests, rng, c.dedupInBatch)
				req := &rpb.BatchReadBlobsRequest{
					InstanceName: instance,
					Digests:      batch,
				}
				var batchBytes int64
				for _, d := range batch {
					batchBytes += d.SizeBytes
				}

				cAtStart := inflight.Add(1)
				startOff := time.Since(benchStart)
				var pr peer.Peer
				rctx, cancel := context.WithTimeout(ctx, c.perRPCTimeout)
				_, err := cas.BatchReadBlobs(rctx, req, recvMax, grpc.Peer(&pr))
				cancel()
				dur := time.Since(benchStart) - startOff
				inflight.Add(-1)

				errCode := codes.OK
				if err != nil {
					errCode = status.Code(err)
				}
				var peerAddr string
				if pr.Addr != nil {
					peerAddr = pr.Addr.String()
				}
				resultsMu.Lock()
				results = append(results, rpcResult{
					startNs:    startOff.Nanoseconds(),
					durNs:      dur.Nanoseconds(),
					bytes:      batchBytes,
					digests:    len(batch),
					concurrent: cAtStart,
					errCode:    errCode,
					peerAddr:   peerAddr,
				})
				resultsMu.Unlock()
				if err != nil && c.stopOnError {
					if stopErr.Load() == nil {
						stopErr.Store(&err)
					}
					stopFlag.Store(true)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	totalWall := time.Since(benchStart)
	if ep := stopErr.Load(); ep != nil {
		fmt.Fprintf(os.Stderr, "stopped on error: %v\n", *ep)
	}

	// Sort by start time so CSV is ordered.
	sort.Slice(results, func(i, j int) bool { return results[i].startNs < results[j].startNs })

	// CSV output.
	if c.csvPath != "" {
		if err := writeCSV(c.csvPath, c.label, results); err != nil {
			return fmt.Errorf("writeCSV: %w", err)
		}
		fmt.Fprintf(os.Stderr, "wrote %s (%d rows)\n", c.csvPath, len(results))
	}

	// Summary.
	printSummary(os.Stdout, c.label, results, totalWall, connPool, c.concurrency, c.batchDigests)
	if c.attempts != nil {
		c.attempts.print(os.Stdout)
	}
	latencylb.Dump(os.Stdout)
	return nil
}

// sampleBatch picks batchDigests digests from corpus. When dedupInBatch
// is true, samples without replacement; otherwise with replacement.
func sampleBatch(corpus []digest.Digest, batchDigests int, rng *rand.Rand, dedupInBatch bool) []*rpb.Digest {
	out := make([]*rpb.Digest, batchDigests)
	if !dedupInBatch || batchDigests <= 1 {
		for i := 0; i < batchDigests; i++ {
			out[i] = corpus[rng.Intn(len(corpus))].Proto()
		}
		return out
	}
	// Dedup via a small set. For batchDigests much smaller than len(corpus)
	// this terminates quickly.
	seen := make(map[int]struct{}, batchDigests)
	for i := 0; i < batchDigests; i++ {
		for {
			idx := rng.Intn(len(corpus))
			if _, ok := seen[idx]; ok {
				continue
			}
			seen[idx] = struct{}{}
			out[i] = corpus[idx].Proto()
			break
		}
	}
	return out
}

// -----------------------------------------------------------------------------
// Stats and output
// -----------------------------------------------------------------------------

func writeCSV(path, label string, results []rpcResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fmt.Fprintf(f, "# label=%s\n", label)
	fmt.Fprintln(f, "start_ms,dur_ms,bytes,digests,concurrent_at_start,err_code,peer")
	for _, r := range results {
		fmt.Fprintf(f, "%.3f,%.3f,%d,%d,%d,%s,%s\n",
			float64(r.startNs)/1e6,
			float64(r.durNs)/1e6,
			r.bytes, r.digests, r.concurrent, r.errCode, r.peerAddr)
	}
	return nil
}

func printSummary(w *os.File, label string, results []rpcResult, totalWall time.Duration, connPool, concurrency, batchDigests int) {
	if len(results) == 0 {
		fmt.Fprintf(w, "no results\n")
		return
	}
	durs := make([]int64, 0, len(results))
	var totalBytes int64
	errByCode := make(map[codes.Code]int)
	var maxConcurrent int32
	var callHist latencyHist
	for _, r := range results {
		callHist.observe(time.Duration(r.durNs))
		if r.errCode == codes.OK {
			durs = append(durs, r.durNs)
			totalBytes += r.bytes
		} else {
			errByCode[r.errCode]++
		}
		if r.concurrent > maxConcurrent {
			maxConcurrent = r.concurrent
		}
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	pctile := func(p float64) time.Duration {
		if len(durs) == 0 {
			return 0
		}
		idx := int(float64(len(durs)-1) * p)
		return time.Duration(durs[idx])
	}
	mean := time.Duration(0)
	if len(durs) > 0 {
		var sum int64
		for _, d := range durs {
			sum += d
		}
		mean = time.Duration(sum / int64(len(durs)))
	}
	aggregateMBps := 0.0
	if totalWall > 0 {
		aggregateMBps = float64(totalBytes) / totalWall.Seconds() / (1024 * 1024)
	}
	perConnMBps := 0.0
	if connPool > 0 {
		perConnMBps = aggregateMBps / float64(connPool)
	}
	perWorkerMBps := 0.0
	if concurrency > 0 {
		perWorkerMBps = aggregateMBps / float64(concurrency)
	}

	fmt.Fprintf(w, "=== casbench summary ===\n")
	if label != "" {
		fmt.Fprintf(w, "label: %s\n", label)
	}
	fmt.Fprintf(w, "config: concurrency=%d batch_digests=%d conn_pool=%d\n",
		concurrency, batchDigests, connPool)
	fmt.Fprintf(w, "rpcs: total=%d ok=%d\n", len(results), len(durs))
	// Call-out specific failure codes the caller is likely to care about,
	// printed even when count is 0 so they always appear in the summary.
	for _, c := range []codes.Code{
		codes.DeadlineExceeded,
		codes.Canceled,
		codes.ResourceExhausted,
		codes.Unavailable,
		codes.Unknown,
		codes.Internal,
		codes.Aborted,
	} {
		if n, ok := errByCode[c]; ok {
			fmt.Fprintf(w, "  %-20s %d\n", c, n)
		}
	}
	// Any other non-OK codes not called out above.
	for c, n := range errByCode {
		switch c {
		case codes.DeadlineExceeded, codes.Canceled, codes.ResourceExhausted,
			codes.Unavailable, codes.Unknown, codes.Internal, codes.Aborted:
			continue
		default:
			fmt.Fprintf(w, "  %-20s %d\n", c, n)
		}
	}
	fmt.Fprintf(w, "wall:  total=%s max_inflight=%d\n",
		totalWall.Round(time.Millisecond), maxConcurrent)
	fmt.Fprintf(w, "bytes: total=%d (%.2f MB)\n", totalBytes, float64(totalBytes)/(1024*1024))
	fmt.Fprintf(w, "rpc latency:\n")
	fmt.Fprintf(w, "  mean=%s p50=%s p90=%s p99=%s max=%s\n",
		mean.Round(time.Microsecond),
		pctile(0.50).Round(time.Microsecond),
		pctile(0.90).Round(time.Microsecond),
		pctile(0.99).Round(time.Microsecond),
		pctile(1.0).Round(time.Microsecond))
	fmt.Fprintf(w, "throughput:\n")
	fmt.Fprintf(w, "  aggregate=%.2f MB/s  per_conn=%.2f MB/s  per_worker=%.2f MB/s\n",
		aggregateMBps, perConnMBps, perWorkerMBps)
	fmt.Fprintf(w, "  rpc_rate=%.1f /s  ok_rpc_rate=%.1f /s\n",
		float64(len(results))/totalWall.Seconds(),
		float64(len(durs))/totalWall.Seconds())
	fmt.Fprintf(w, "call latency histogram (what the caller sees, post-retry):\n")
	callHist.print(w, "  ")

	printPerPeerStats(w, results)
}

// printPerPeerStats groups successful RPCs by remote peer address and
// prints a per-peer latency summary. This tells us whether the 4 GFEs
// we reach actually have different latency profiles from our vantage
// point, which is the prerequisite to deciding whether a latency-aware
// custom balancer would be worth building.
func printPerPeerStats(w *os.File, results []rpcResult) {
	type bucket struct {
		count  int64
		sumNs  int64
		bytes  int64
		durs   []int64
	}
	byPeer := make(map[string]*bucket)
	for _, r := range results {
		if r.errCode != codes.OK {
			continue
		}
		addr := r.peerAddr
		if addr == "" {
			addr = "<unknown>"
		}
		b, ok := byPeer[addr]
		if !ok {
			b = &bucket{}
			byPeer[addr] = b
		}
		b.count++
		b.sumNs += r.durNs
		b.bytes += r.bytes
		b.durs = append(b.durs, r.durNs)
	}
	if len(byPeer) == 0 {
		return
	}
	addrs := make([]string, 0, len(byPeer))
	for a := range byPeer {
		addrs = append(addrs, a)
	}
	sort.Slice(addrs, func(i, j int) bool {
		return byPeer[addrs[i]].count > byPeer[addrs[j]].count
	})
	fmt.Fprintf(w, "per-peer latency (remote subchannel actually used per RPC):\n")
	fmt.Fprintf(w, "  %-42s %8s %8s %8s %8s %8s %10s\n",
		"peer", "count", "share", "mean", "p50", "p99", "MB/s")
	var maxMean, minMean float64 = 0, math.MaxFloat64
	for _, a := range addrs {
		b := byPeer[a]
		sort.Slice(b.durs, func(i, j int) bool { return b.durs[i] < b.durs[j] })
		p := func(q float64) time.Duration {
			if len(b.durs) == 0 {
				return 0
			}
			idx := int(float64(len(b.durs)-1) * q)
			return time.Duration(b.durs[idx])
		}
		mean := time.Duration(b.sumNs / b.count)
		// Per-peer MB/s is bytes / sum-of-serial-latencies (how much a
		// single-stream worker would get out of this peer).
		mbps := 0.0
		if b.sumNs > 0 {
			mbps = float64(b.bytes) / (float64(b.sumNs) / 1e9) / (1024 * 1024)
		}
		share := 100 * float64(b.count) / float64(len(results))
		meanS := mean.Seconds()
		if meanS > maxMean {
			maxMean = meanS
		}
		if meanS < minMean {
			minMean = meanS
		}
		fmt.Fprintf(w, "  %-42s %8d %7.1f%% %8s %8s %8s %10.2f\n",
			a, b.count, share,
			mean.Round(time.Millisecond),
			p(0.5).Round(time.Millisecond),
			p(0.99).Round(time.Millisecond),
			mbps)
	}
	if minMean > 0 && len(addrs) > 1 {
		dispersion := 100 * (maxMean/minMean - 1)
		fmt.Fprintf(w, "  peer-mean-latency dispersion: %.1f%% (max/min)\n", dispersion)
	}
}

// -----------------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------------

func loadCorpus(path string) ([]digest.Digest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(b), "\n")
	out := make([]digest.Digest, 0, len(lines))
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		d, err := digest.Parse(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		if d.IsZero() {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

func newRNG(seed int64) *rand.Rand {
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	return rand.New(rand.NewSource(seed))
}

// genBlobContent produces deterministic blob bytes from (salt, index, size).
// The content is derived from an xorshift64 PRNG seeded by sha256 of the
// salt + index, so distinct (salt, index) pairs yield distinct content,
// but repeated calls with the same inputs yield the same bytes.
// Using a PRNG stream instead of hash tiling avoids trivial compressibility.
func genBlobContent(salt string, i int, size int) []byte {
	h := sha256.Sum256([]byte(salt + "::" + strconv.Itoa(i)))
	seed := binary.LittleEndian.Uint64(h[:8])
	if seed == 0 {
		seed = 0x9E3779B97F4A7C15 // golden ratio, any non-zero works
	}
	buf := make([]byte, size)
	state := seed
	idx := 0
	for idx+8 <= size {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		binary.LittleEndian.PutUint64(buf[idx:], state)
		idx += 8
	}
	if idx < size {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		var last [8]byte
		binary.LittleEndian.PutUint64(last[:], state)
		copy(buf[idx:], last[:size-idx])
	}
	return buf
}

func digestOf(buf []byte) digest.Digest {
	h := sha256.Sum256(buf)
	return digest.Digest{
		Hash:      hex.EncodeToString(h[:]),
		SizeBytes: int64(len(buf)),
	}
}

// attemptCounter is a gRPC stats.Handler that observes per-attempt RPC
// Begin/End pairs. grpc-go's retry middleware retries internally and only
// surfaces the final result to the caller, so a stats.Handler is the
// cleanest way to see retries, deadlines hit, cancellations, and the
// per-attempt latency distribution that the caller side cannot see.
type attemptCounter struct {
	mu         sync.Mutex
	byCode     map[codes.Code]int64
	byMethod   map[string]*methodStats
	hist       latencyHist // aggregate per-attempt latency histogram
	remoteConn map[string]int64 // remote addr -> number of subchannels we've seen dial to it
}

type methodStats struct {
	attempts int64
	byCode   map[codes.Code]int64
	hist     latencyHist
}

func newAttemptCounter() *attemptCounter {
	return &attemptCounter{
		byCode:     make(map[codes.Code]int64),
		byMethod:   make(map[string]*methodStats),
		remoteConn: make(map[string]int64),
	}
}

// TagRPC is required by stats.Handler. We pull the method name from
// RPCTagInfo and stash it (plus a placeholder for begin-time) in ctx so
// HandleRPC can attribute per-method counts and per-attempt latency.
func (a *attemptCounter) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	return context.WithValue(ctx, rpcMethodKey{}, info.FullMethodName)
}

func (a *attemptCounter) HandleRPC(ctx context.Context, s stats.RPCStats) {
	end, ok := s.(*stats.End)
	if !ok {
		return
	}
	code := status.Code(end.Error)
	method, _ := ctx.Value(rpcMethodKey{}).(string)
	dur := end.EndTime.Sub(end.BeginTime)

	a.mu.Lock()
	defer a.mu.Unlock()
	a.byCode[code]++
	a.hist.observe(dur)
	ms, ok := a.byMethod[method]
	if !ok {
		ms = &methodStats{byCode: make(map[codes.Code]int64)}
		a.byMethod[method] = ms
	}
	ms.attempts++
	ms.byCode[code]++
	ms.hist.observe(dur)
}

// TagConn records each unique remote address as gRPC establishes
// subchannels. With the google.golang.org/api gtransport.DialPool, each
// pool slot is its own grpc.ClientConn with its own DNS resolver, so
// different slots may dial different IPs if DNS returns multiple.
// round_robin LB within one ClientConn may add more subchannels when
// multiple IPs come back.
func (a *attemptCounter) TagConn(ctx context.Context, info *stats.ConnTagInfo) context.Context {
	if info == nil || info.RemoteAddr == nil {
		return ctx
	}
	addr := info.RemoteAddr.String()
	a.mu.Lock()
	a.remoteConn[addr]++
	a.mu.Unlock()
	return ctx
}
func (a *attemptCounter) HandleConn(context.Context, stats.ConnStats) {}

func (a *attemptCounter) print(w *os.File) {
	a.mu.Lock()
	defer a.mu.Unlock()

	var total int64
	for _, n := range a.byCode {
		total += n
	}
	fmt.Fprintf(w, "gRPC attempts (per-attempt, includes retries): total=%d\n", total)
	codesList := make([]codes.Code, 0, len(a.byCode))
	for c := range a.byCode {
		codesList = append(codesList, c)
	}
	sort.Slice(codesList, func(i, j int) bool { return codesList[i] < codesList[j] })
	for _, c := range codesList {
		n := a.byCode[c]
		fmt.Fprintf(w, "  %-22s %d (%.2f%%)\n", c.String(), n, 100*float64(n)/float64(total))
	}

	// Per-attempt latency histogram (aggregate).
	fmt.Fprintf(w, "attempt latency histogram:\n")
	a.hist.print(w, "  ")

	// Remote backend distribution. Each entry is a (peer addr, number
	// of subchannels observed dialing to it). Tells us whether pool
	// scaling buys us more backend IPs or just more sockets to the
	// same few frontend LBs.
	if len(a.remoteConn) > 0 {
		var totalSubchannels int64
		addrs := make([]string, 0, len(a.remoteConn))
		for addr := range a.remoteConn {
			addrs = append(addrs, addr)
			totalSubchannels += a.remoteConn[addr]
		}
		sort.Slice(addrs, func(i, j int) bool { return a.remoteConn[addrs[i]] > a.remoteConn[addrs[j]] })
		fmt.Fprintf(w, "remote backends: %d unique addr(s), %d subchannels total\n",
			len(a.remoteConn), totalSubchannels)
		// Cap to first 12 entries so very large pools don't flood the log.
		show := len(addrs)
		if show > 12 {
			show = 12
		}
		for i := 0; i < show; i++ {
			fmt.Fprintf(w, "  %-42s %d\n", addrs[i], a.remoteConn[addrs[i]])
		}
		if show < len(addrs) {
			fmt.Fprintf(w, "  ... and %d more\n", len(addrs)-show)
		}
	}

	// Per-method breakdown is only interesting when >1 method was seen
	// or the method had non-OK codes.
	methods := make([]string, 0, len(a.byMethod))
	for m := range a.byMethod {
		methods = append(methods, m)
	}
	sort.Strings(methods)
	for _, m := range methods {
		ms := a.byMethod[m]
		var nonOK int64
		for c, n := range ms.byCode {
			if c != codes.OK {
				nonOK += n
			}
		}
		if nonOK == 0 && len(a.byMethod) == 1 {
			// Only one method and all OK: already covered by top-level
			// aggregate; skip to keep output tight.
			continue
		}
		if nonOK == 0 {
			fmt.Fprintf(w, "  %s: %d attempts (all OK)\n", m, ms.attempts)
			continue
		}
		fmt.Fprintf(w, "  %s: %d attempts\n", m, ms.attempts)
		mcodes := make([]codes.Code, 0, len(ms.byCode))
		for c := range ms.byCode {
			mcodes = append(mcodes, c)
		}
		sort.Slice(mcodes, func(i, j int) bool { return mcodes[i] < mcodes[j] })
		for _, c := range mcodes {
			fmt.Fprintf(w, "    %-22s %d\n", c.String(), ms.byCode[c])
		}
	}
}

type rpcMethodKey struct{}

// latencyHist is a fixed-bucket histogram over durations. There is one
// count slot per bucket label: the first len(latencyBucketsNs) buckets
// cover [prev, threshold), and the last (overflow) slot covers anything
// past the last threshold.
type latencyHist struct {
	counts [len(latencyBucketLabels)]int64
}

// latencyBucketsNs are upper bounds (exclusive) for each bucket, in
// nanoseconds. The final bucket covers everything >= the last value.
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
	"<1ms",
	"1-10ms",
	"10-50ms",
	"50-100ms",
	"100-200ms",
	"200-500ms",
	"500ms-1s",
	"1-2s",
	"2-5s",
	"5-10s",
	"10-30s",
	"30-60s",
	"60-120s",
	"120s+",
}

func (h *latencyHist) observe(d time.Duration) {
	ns := d.Nanoseconds()
	for i, b := range latencyBucketsNs {
		if ns < b {
			h.counts[i]++
			return
		}
	}
	h.counts[len(latencyBucketsNs)]++
}

func (h *latencyHist) total() int64 {
	var t int64
	for _, c := range h.counts {
		t += c
	}
	return t
}

func (h *latencyHist) print(w *os.File, indent string) {
	total := h.total()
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
