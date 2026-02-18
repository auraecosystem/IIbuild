// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

// SubstitutionType represents a pair of a substitution pattern in GN and Ninja.
type SubstitutionType interface {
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

// SubstitutionSource represents the {{source}} substitution.
type SubstitutionSource struct{}

func (SubstitutionSource) String() string      { return "{{source}}" }
func (SubstitutionSource) NinjaString() string { return "${in}" }

// SubstitutionOutput represents the {{output}} substitution.
type SubstitutionOutput struct{}

func (SubstitutionOutput) String() string      { return "{{output}}" }
func (SubstitutionOutput) NinjaString() string { return "${out}" }

var generalSubstitutions = []SubstitutionType{
	SubstitutionSource{},
	SubstitutionOutput{},
}
