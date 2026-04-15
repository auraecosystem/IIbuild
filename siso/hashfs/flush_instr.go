// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// flushRecord captures one Flush call for later analysis.
type flushRecord struct {
	id           int64
	startWall    time.Time   // relative to process start
	duration     time.Duration
	numFiles     int         // files argument to Flush
	numPending   int         // entries needing download
	pendingBytes int64       // sum of digest SizeBytes over pending
	strategy     string      // "pipelined", "sequential", "spawn", "none"
	concurrent   int64       // concurrent Flushes in flight when started
	inFlightBytes int64      // global in-flight bytes when started

	// Phase breakdown. Wall time for collect; cumulative across spawned
	// goroutines for the rest (may exceed wall duration for parallel
	// Flushes). Useful as ratios and for distinguishing sema-bound from
	// RPC-bound from disk-bound Flushes.
	collect       time.Duration // wall time from Flush entry to end of pending-collect loop
	batchFetchSum time.Duration // sum of GetMulti wall times across sub-batches
	semaWaitSum   time.Duration // sum of FlushSemaphore.WaitAcquire durations across spawns
	diskWriteSum  time.Duration // sum of entry.flush (disk write) durations across spawns
	numSpawns     int64         // count of spawnFlush calls made by this Flush
}

// flushPhases accumulates per-Flush phase timings from multiple goroutines.
type flushPhases struct {
	collect       time.Duration // set once from Flush, not atomic
	batchFetchNs  atomic.Int64  // sum of GetMulti wall times
	semaWaitNs    atomic.Int64  // sum of FlushSemaphore.WaitAcquire durations
	diskWriteNs   atomic.Int64  // sum of entry.flush durations
	numSpawns     atomic.Int64
}

var (
	flushStartTime       = time.Now()
	flushIDCounter       atomic.Int64
	inFlightFlushCount   atomic.Int64
	inFlightFlushBytes   atomic.Int64
	peakConcurrentFlushes atomic.Int64
	peakInFlightBytes    atomic.Int64

	flushRecordsMu sync.Mutex
	flushRecords   []flushRecord
)

// recordFlushStart registers a new in-flight Flush and returns an ID
// and snapshot of the global state at start.
func recordFlushStart(numFiles, numPending int, pendingBytes int64, strategy string) (id int64, startWall time.Time, concurrent, inflight int64) {
	id = flushIDCounter.Add(1)
	startWall = flushStartTime.Add(time.Since(flushStartTime))
	concurrent = inFlightFlushCount.Add(1)
	inflight = inFlightFlushBytes.Add(pendingBytes)

	// Update peaks
	for {
		prev := peakConcurrentFlushes.Load()
		if concurrent <= prev || peakConcurrentFlushes.CompareAndSwap(prev, concurrent) {
			break
		}
	}
	for {
		prev := peakInFlightBytes.Load()
		if inflight <= prev || peakInFlightBytes.CompareAndSwap(prev, inflight) {
			break
		}
	}
	return id, startWall, concurrent, inflight
}

// recordFlushEnd finishes an in-flight Flush and appends a record.
func recordFlushEnd(id int64, startWall time.Time, duration time.Duration, numFiles, numPending int, pendingBytes int64, strategy string, concurrent, inflight int64, phases *flushPhases) {
	inFlightFlushCount.Add(-1)
	inFlightFlushBytes.Add(-pendingBytes)

	r := flushRecord{
		id:            id,
		startWall:     startWall,
		duration:      duration,
		numFiles:      numFiles,
		numPending:    numPending,
		pendingBytes:  pendingBytes,
		strategy:      strategy,
		concurrent:    concurrent,
		inFlightBytes: inflight,
	}
	if phases != nil {
		r.collect = phases.collect
		r.batchFetchSum = time.Duration(phases.batchFetchNs.Load())
		r.semaWaitSum = time.Duration(phases.semaWaitNs.Load())
		r.diskWriteSum = time.Duration(phases.diskWriteNs.Load())
		r.numSpawns = phases.numSpawns.Load()
	}

	flushRecordsMu.Lock()
	flushRecords = append(flushRecords, r)
	flushRecordsMu.Unlock()
}

// DumpFlushStats writes a CSV summary of all Flush calls to the given path.
// Also writes an aggregate summary header.
func DumpFlushStats(path string) error {
	flushRecordsMu.Lock()
	records := make([]flushRecord, len(flushRecords))
	copy(records, flushRecords)
	flushRecordsMu.Unlock()

	// Sort by start time.
	sort.Slice(records, func(i, j int) bool {
		return records[i].startWall.Before(records[j].startWall)
	})

	// Aggregate stats
	var totalBytes int64
	var totalPending int
	byStrategy := map[string]int{}
	byStrategyBytes := map[string]int64{}
	var totalDur, totalCollect, totalBatchFetch, totalSemaWait, totalDiskWrite time.Duration
	var totalSpawns int64
	for _, r := range records {
		totalBytes += r.pendingBytes
		totalPending += r.numPending
		byStrategy[r.strategy]++
		byStrategyBytes[r.strategy] += r.pendingBytes
		totalDur += r.duration
		totalCollect += r.collect
		totalBatchFetch += r.batchFetchSum
		totalSemaWait += r.semaWaitSum
		totalDiskWrite += r.diskWriteSum
		totalSpawns += r.numSpawns
	}

	// Sort by pendingBytes desc to find top flushes.
	byBytes := make([]flushRecord, len(records))
	copy(byBytes, records)
	sort.Slice(byBytes, func(i, j int) bool {
		return byBytes[i].pendingBytes > byBytes[j].pendingBytes
	})

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	fmt.Fprintf(f, "# Flush instrumentation summary\n")
	fmt.Fprintf(f, "# process_start=%s\n", flushStartTime.Format(time.RFC3339))
	fmt.Fprintf(f, "# total_flush_calls=%d\n", len(records))
	fmt.Fprintf(f, "# total_pending_bytes=%d (%.2f MB)\n", totalBytes, float64(totalBytes)/1024/1024)
	fmt.Fprintf(f, "# total_pending_entries=%d\n", totalPending)
	fmt.Fprintf(f, "# peak_concurrent_flushes=%d\n", peakConcurrentFlushes.Load())
	fmt.Fprintf(f, "# peak_in_flight_bytes=%d (%.2f MB)\n", peakInFlightBytes.Load(), float64(peakInFlightBytes.Load())/1024/1024)
	fmt.Fprintf(f, "# sum_flush_duration=%s\n", totalDur)
	fmt.Fprintf(f, "#\n")
	fmt.Fprintf(f, "# Phase breakdown (wall for collect, cumulative across spawns for the rest):\n")
	fmt.Fprintf(f, "#   sum_collect=%s\n", totalCollect)
	fmt.Fprintf(f, "#   sum_batch_fetch=%s\n", totalBatchFetch)
	fmt.Fprintf(f, "#   sum_sema_wait=%s\n", totalSemaWait)
	fmt.Fprintf(f, "#   sum_disk_write=%s\n", totalDiskWrite)
	fmt.Fprintf(f, "#   sum_spawns=%d\n", totalSpawns)
	fmt.Fprintf(f, "#\n")
	fmt.Fprintf(f, "# By strategy:\n")
	for strat, count := range byStrategy {
		fmt.Fprintf(f, "#   %s: %d calls, %.2f MB pending\n", strat, count, float64(byStrategyBytes[strat])/1024/1024)
	}
	fmt.Fprintf(f, "#\n")
	fmt.Fprintf(f, "# Top 30 Flush calls by pending bytes:\n")
	for i := 0; i < 30 && i < len(byBytes); i++ {
		r := byBytes[i]
		fmt.Fprintf(f, "#   id=%d wall=%.1fs dur=%s files=%d pending=%d bytes=%d (%.2f MB) strategy=%s concurrent=%d inflight_MB=%.1f collect=%s bfetch=%s semawait=%s dwrite=%s spawns=%d\n",
			r.id, r.startWall.Sub(flushStartTime).Seconds(), r.duration,
			r.numFiles, r.numPending, r.pendingBytes, float64(r.pendingBytes)/1024/1024,
			r.strategy, r.concurrent, float64(r.inFlightBytes)/1024/1024,
			r.collect, r.batchFetchSum, r.semaWaitSum, r.diskWriteSum, r.numSpawns)
	}
	fmt.Fprintf(f, "#\n")
	fmt.Fprintf(f, "id,wall_s,duration_ms,num_files,num_pending,pending_bytes,strategy,concurrent,inflight_bytes,collect_ms,batch_fetch_ms,sema_wait_ms,disk_write_ms,num_spawns\n")
	for _, r := range records {
		fmt.Fprintf(f, "%d,%.3f,%.3f,%d,%d,%d,%s,%d,%d,%.3f,%.3f,%.3f,%.3f,%d\n",
			r.id, r.startWall.Sub(flushStartTime).Seconds(), float64(r.duration.Microseconds())/1000,
			r.numFiles, r.numPending, r.pendingBytes, r.strategy, r.concurrent, r.inFlightBytes,
			float64(r.collect.Microseconds())/1000,
			float64(r.batchFetchSum.Microseconds())/1000,
			float64(r.semaWaitSum.Microseconds())/1000,
			float64(r.diskWriteSum.Microseconds())/1000,
			r.numSpawns)
	}
	return nil
}
