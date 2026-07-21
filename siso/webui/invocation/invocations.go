// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package invocation

import (
	"iter"

	"go.chromium.org/build/siso/build"
)

// Provider serves data for one or more invocations.
// A provider could be a wrapper around an outdir e.g. out/Default, an uploaded siso_metrics.json, etc.
type Provider[T Invocation] interface {
	Get(id string) T
	All() iter.Seq[T]
	Latest() T
}

// Invocation represents data for a single build invocation.
type Invocation interface {
	ID() string
	Steps() []*build.StepMetric // TODO: rename to StepMetrics
}
