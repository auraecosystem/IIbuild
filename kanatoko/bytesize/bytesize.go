// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package bytesize provides types for human-readable byte sizes and throughput.
package bytesize

import (
	"fmt"
	"strconv"
	"strings"
)

// ByteSize represents a size in bytes with human-readable formatting.
type ByteSize int64

const (
	KiB ByteSize = 1024
	MiB          = 1024 * KiB
	GiB          = 1024 * MiB
)

func (s ByteSize) String() string {
	switch {
	case s >= GiB:
		return fmt.Sprintf("%.2fGiB", float64(s)/float64(GiB))
	case s >= MiB:
		return fmt.Sprintf("%.2fMiB", float64(s)/float64(MiB))
	case s >= KiB:
		return fmt.Sprintf("%.2fKiB", float64(s)/float64(KiB))
	default:
		return fmt.Sprintf("%dB", s)
	}
}

func (s *ByteSize) Set(val string) error {
	val = strings.ToLower(strings.TrimSpace(val))
	multiplier := 1
	suffix := ""

	if strings.HasSuffix(val, "k") {
		multiplier = 1024
		suffix = "k"
	} else if strings.HasSuffix(val, "m") {
		multiplier = 1024 * 1024
		suffix = "m"
	} else if strings.HasSuffix(val, "g") {
		multiplier = 1024 * 1024 * 1024
		suffix = "g"
	}

	if suffix != "" {
		val = strings.TrimSuffix(val, suffix)
	}

	size, err := strconv.Atoi(val)
	if err != nil {
		return fmt.Errorf("invalid size format: %w", err)
	}

	*s = ByteSize(size * multiplier)
	return nil
}
