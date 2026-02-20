// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import (
	"iter"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
)

// ResolverContext provides context to a [ResolverFn], allowing only indirect access to underlying target data.
type ResolverContext struct {
	// Label is the label of the target being resolved.
	Label environment.Label
	// DeclareTool declares a tool call.
	DeclareTool func(tool string, source fs.SourceFile, inputs []fs.SourceFile, outputName string, args map[string]string) (fs.SourceFile, error)
	// StringFor returns the string for the variable, if it accepts strings.
	StringFor func(varName string) (string, error)
	// StringForDefault returns the string for the variable, or a default value.
	StringForDefault func(varName string, defaultValue string) string
	// SourceFileFor returns the source file for the variable, if it accepts a file.
	SourceFileFor func(varName string) (fs.SourceFile, error)
	// SourceFilesFor returns an iterator over source files for the variable, if it accepts file lists.
	SourceFilesFor func(varName string) iter.Seq2[fs.SourceFile, error]
	// ResolvedTargetsFor returns an iterator over labels and resolutions for the variable,
	// if it accepts target lists.
	ResolvedTargetsFor func(varName string) iter.Seq2[LabelResolutionPair, error]
	// LabelMapFor returns a map of aliases to labels for the variable, if it accepts label maps.
	LabelMapFor func(varName string) (map[string]environment.Label, error)
}

// A ResolverFn tries to resolve a target.
// It returns an error instead if processing fails.
type ResolverFn = func(ResolverContext) (ResolutionMetadata, error)

// A Resolution of a target records the actions that a target performs, and any metadata that
// may be relevant to targets waiting for this target to be resolved.
type Resolution struct {
	Actions  []RunToolAction
	Metadata ResolutionMetadata
}

// A RunToolAction represents a call to a tool inside the current toolchain.
type RunToolAction struct {
	Tool   string
	Source fs.SourceFile
	Inputs []fs.SourceFile
	Output fs.SourceFile
	// Alias is an optional crate name alias for the source.
	// TODO: should this be in Args?
	Args map[string]string
}

// LabelResolutionPair represents a label and its resolution.
type LabelResolutionPair struct {
	Label      environment.Label
	Resolution Resolution
}

// ResolutionMetadata represents metadata provided by target resolvers,
// that dependent target resolvers may access.
// A target resolver must at minimum return its outputs, but can choose to provide
// additional metadata.
type ResolutionMetadata interface {
	// Outputs returns the output(s) from this target.
	Outputs() []fs.SourceFile
}
