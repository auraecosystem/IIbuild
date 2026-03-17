// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package bytesize

import (
	"fmt"
	"time"
)

// Throughput represents a data transfer rate as a byte count over a duration.
type Throughput struct {
	Size     ByteSize
	Duration time.Duration
}

func (t Throughput) String() string {
	bps := float64(t.Size) / t.Duration.Seconds()
	switch {
	case bps >= float64(GiB):
		return fmt.Sprintf("%.2fGiB/s", bps/float64(GiB))
	case bps >= float64(MiB):
		return fmt.Sprintf("%.2fMiB/s", bps/float64(MiB))
	case bps >= float64(KiB):
		return fmt.Sprintf("%.2fKiB/s", bps/float64(KiB))
	default:
		return fmt.Sprintf("%.2fB/s", bps)
	}
}
