// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
)

// An Item is a named node in the GN dependency graph.
type Item interface {
	Label() environment.Label
	DefinedFrom() parse.Node
}
