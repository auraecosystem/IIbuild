// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package invocation

import (
	"iter"

	"go.chromium.org/build/siso/build"
)

// Provider is a strategy that owns one or more invocations.
//
// For example:
//
//   - An outdir provider owns the lifecycle of finding all outdirs (out/Default,
//     out/Release, etc.) under a single workspace.
//     Each outdir is its own [Group] of one or more invocations.
//
//   - Uploaded metric providers own multiple siso_metrics.json.
type Provider[T Invocation] interface {
	Get(groupID string) (Group[T], error)
	Invalidate(groupID string)
}

// Group contains one or more invocations that are related to each other.
// For example all invocations in the same outdir should be one group.
// We don't know whether multiple siso_metrics.json came from the same outdir,
// so they should be grouped by themselves.
type Group[T Invocation] interface {
	// Get returns an invocation from this group based on a known build ID.
	Get(id string) T
	// All returns an iterator over all invocations from this group.
	All() iter.Seq[T]
	// Latest returns the most recent invocation in this group.
	Latest() T
}

// Invocation represents data for a single build invocation.
type Invocation interface {
	// ID returns the build ID.
	ID() string
	// Steps returns all build steps run in this invocation.
	Steps() []*build.StepMetric // TODO: rename to StepMetrics
}
