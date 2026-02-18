// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

// SubstitutionPart represents a part of a substitution pattern in GN and Ninja.
type SubstitutionPart interface {
	// String is the GN representation, e.g. "{{response_file_name}}"
	String() string
	// NinjaString is the Ninja representation, e.g. "${rspfile}"
	NinjaString() string
}

// SubstitutionLiteral is a literal string inside a substitution pattern.
type SubstitutionLiteral struct {
	Literal string
}

func (s SubstitutionLiteral) String() string      { return s.Literal }
func (s SubstitutionLiteral) NinjaString() string { return s.Literal }

// SubstitutionVar represents a variable substitution in GN and Ninja.
type SubstitutionVar struct {
	GN, Ninja string
}

func (s SubstitutionVar) String() string      { return s.GN }
func (s SubstitutionVar) NinjaString() string { return s.Ninja }

var substitutionSource = SubstitutionVar{"{{source}}", "${in}"}
var substitutionOutput = SubstitutionVar{"{{output}}", "${out}"}

var generalSubstitutions = []SubstitutionPart{
	substitutionSource,
	substitutionOutput,
}
