// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package syntaxtesting provides test double for testing.
package syntaxtesting

import "go.chromium.org/build/gong/gn/syntax"

// TokenizeString reads a string input source and returns a list of tokens.
//
// This function is provided as a test utility function as it is not necessary
// to be part of the public API.
//
// Consumers that wish to use a string input source for non-testing purpose
// should use their own implementation of [syntax.InputSource] instead.
func TokenizeString(contents string) ([]syntax.Token, error) {
	return syntax.Tokenize(stringInputSource{contents})
}

// stringInputSource is a simple string implementation of [syntax.InputSource].
type stringInputSource struct {
	contents string
}

func (m stringInputSource) Contents() []byte    { return []byte(m.contents) }
func (m stringInputSource) DisplayName() string { return "test.gni" }

// Equal returns whether the two [stringInputSource]s have equal contents.
// Any other [syntax.InputSource] is considered non-equal.
func (m stringInputSource) Equal(other syntax.InputSource) bool {
	if o, ok := other.(stringInputSource); ok {
		return m.contents == o.contents
	}
	return false
}
