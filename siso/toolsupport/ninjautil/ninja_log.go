// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninjautil

import (
	"context"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ninjaLogJoinBuf pools the byte buffer that WriteNinjaLogEntries uses
// to feed the command into the fnv hasher. Pooled so the per-step call
// doesn't allocate a fresh strings.Join result + []byte copy each time.
var ninjaLogJoinBuf = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 4096)
		return &b
	},
}

// File name of ninja log.
const ninjaLogName = ".ninja_log"

// Ninja log format version.
const ninjaLogVersion = 5

// InitializeNinjaLog creates or truncates the ninja log file (.ninja_log) for writing
// and writes the version header.
func InitializeNinjaLog(outDir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(outDir, ninjaLogName), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(f, "# ninja log v%d\n", ninjaLogVersion)
	return f, nil
}

// WriteNinjaLogEntries writes ninja log entries for a command.
// Note that the log entries are not compatible with Ninja, yet.
// TODO: b/298594790
//   - Implement MurmurHash64A as Ninja.
//   - Make mtime compatible on Windows.
func WriteNinjaLogEntries(ctx context.Context, w io.Writer, start, end int64, mtime time.Time, outputs, command []string) {
	bp := ninjaLogJoinBuf.Get().(*[]byte)
	buf := (*bp)[:0]
	for i, c := range command {
		if i > 0 {
			buf = append(buf, ' ')
		}
		buf = append(buf, c...)
	}
	h := fnv.New64()
	h.Write(buf)
	*bp = buf
	ninjaLogJoinBuf.Put(bp)

	hash := hex.EncodeToString(h.Sum(nil))
	for _, out := range outputs {
		fmt.Fprintf(w, "%d\t%d\t%d\t%s\t%s\n", start, end, mtime.UnixNano(), out, hash)
	}
}
