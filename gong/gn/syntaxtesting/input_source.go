// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package syntaxtesting

import (
	"go.chromium.org/build/gong/gn/syntax"
)

// StringInputSource is a simple string implementation of [syntax.InputSource].
type StringInputSource struct {
	contents string
}

func (m StringInputSource) Contents() []byte    { return []byte(m.contents) }
func (m StringInputSource) DisplayName() string { return "test.gni" }

// Equal returns whether the two [StringInputSource]s have equal contents.
// Any other [syntax.InputSource] is considered non-equal.
func (m StringInputSource) Equal(other syntax.InputSource) bool {
	if o, ok := other.(StringInputSource); ok {
		return m.contents == o.contents
	}
	return false
}
