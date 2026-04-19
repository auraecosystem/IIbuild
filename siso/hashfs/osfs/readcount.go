// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package osfs

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
)

const readStackDepth = 6

type readBucket struct {
	stack [readStackDepth]uintptr
	count atomic.Int64
	bytes atomic.Int64
}

var readBuckets sync.Map // map[[readStackDepth]uintptr]*readBucket

//go:noinline
func RecordRead(n int) {
	var pcs [readStackDepth]uintptr
	// skip: runtime.Callers, RecordRead, file.Read.
	// first recorded frame is the caller of file.Read (io.ReadFull, bufio.fill, etc).
	runtime.Callers(3, pcs[:])
	if v, ok := readBuckets.Load(pcs); ok {
		b := v.(*readBucket)
		b.count.Add(1)
		b.bytes.Add(int64(n))
		return
	}
	nb := &readBucket{stack: pcs}
	actual, _ := readBuckets.LoadOrStore(pcs, nb)
	b := actual.(*readBucket)
	b.count.Add(1)
	b.bytes.Add(int64(n))
}

// ReportReadCalls writes a summary of RecordRead samples to stderr.
// It is intended to be called once, typically from HashFS.Close.
func ReportReadCalls(ctx context.Context) {
	type row struct {
		count int64
		bytes int64
		stack [readStackDepth]uintptr
	}
	var rows []row
	var totalCount, totalBytes int64
	readBuckets.Range(func(k, v any) bool {
		b := v.(*readBucket)
		c := b.count.Load()
		by := b.bytes.Load()
		rows = append(rows, row{count: c, bytes: by, stack: b.stack})
		totalCount += c
		totalBytes += by
		return true
	})
	printStack := func(pcs [readStackDepth]uintptr) {
		frames := runtime.CallersFrames(pcs[:])
		for {
			f, more := frames.Next()
			if f.PC == 0 {
				break
			}
			fmt.Fprintf(os.Stderr, "      %s\n          %s:%d\n", f.Function, f.File, f.Line)
			if !more {
				break
			}
		}
	}
	fmt.Fprintf(os.Stderr, "\n=== RecordRead total: %d reads, %d bytes (%.1f MiB) ===\n",
		totalCount, totalBytes, float64(totalBytes)/(1024*1024))

	sort.Slice(rows, func(i, j int) bool { return rows[i].count > rows[j].count })
	fmt.Fprintf(os.Stderr, "\n--- Top 40 read sites by CALL COUNT ---\n")
	for i := 0; i < 40 && i < len(rows); i++ {
		r := rows[i]
		fmt.Fprintf(os.Stderr, "  %d calls, %d bytes (%.1f MiB):\n",
			r.count, r.bytes, float64(r.bytes)/(1024*1024))
		printStack(r.stack)
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].bytes > rows[j].bytes })
	fmt.Fprintf(os.Stderr, "\n--- Top 40 read sites by BYTES ---\n")
	for i := 0; i < 40 && i < len(rows); i++ {
		r := rows[i]
		fmt.Fprintf(os.Stderr, "  %d bytes (%.1f MiB), %d calls:\n",
			r.bytes, float64(r.bytes)/(1024*1024), r.count)
		printStack(r.stack)
	}
}
