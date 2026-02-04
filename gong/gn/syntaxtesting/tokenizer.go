// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package syntaxtesting provides test doubles for testing.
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
	return syntax.Tokenize(StringInputSource{contents})
}
