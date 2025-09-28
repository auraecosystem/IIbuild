// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can
// be found in the LICENSE file.

package flags

import (
	"fmt"
	"strconv"
	"strings"
)

// ByteSize is a custom flag type for parsing chunk sizes with unit suffixes.
type ByteSize int

func (s *ByteSize) String() string {
	return fmt.Sprintf("%d", *s)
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
