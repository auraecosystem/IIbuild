// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package metricscmd

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/klauspost/compress/zstd"

	"go.chromium.org/build/siso/build"
)

func loadMetrics(fname string) ([]build.StepMetric, error) {
	f, err := os.Open(fname)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(fname, ".zst") {
		zr, err := zstd.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("zstd reader for %s: %w", fname, err)
		}
		defer zr.Close()
		r = zr
	}
	if strings.HasSuffix(fname, ".gz") {
		gr, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("gzip reader for %s: %w", fname, err)
		}
		defer gr.Close()
		r = gr
	}
	d := json.NewDecoder(r)
	var metrics []build.StepMetric
	for {
		var m build.StepMetric
		err := d.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse error in %s:%d: %w", fname, d.InputOffset(), err)
		}
		metrics = append(metrics, m)
	}
	return metrics, nil
}
