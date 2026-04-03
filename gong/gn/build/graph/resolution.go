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
//
// TODO: this list of functions one for each type of variable is starting to look a bit silly.
type ResolverContext struct {
	// ConfigValues returns the config values for this target.
	ConfigValues ConfigValues
	// NewExpansions creates a new Expansions object.
	NewExpansions func(expansions map[string]string) *Expansions
	// DeclareTool declares a tool call.
	DeclareTool func(tool string, source fs.SourceFile, inputs []fs.SourceFile, outputName string, expansions *Expansions) (fs.OutputPath, error)
	// DeclareScript declares a script call.
	DeclareScript func(script fs.SourceFile, args, outputNames []string, inputs []fs.SourceFile, depfile string, rspfileContent []string) ([]fs.OutputPath, error)
	// LabelKeyedStringMapFor returns the map of labels to strings for the variable, if it accepts
	// a variable that is processed into a map of labels to strings.
	LabelKeyedStringMapFor func(varName string) (map[environment.Label]string, error)
	// StringFor returns the string for the variable, if it accepts strings.
	StringFor func(varName string) (string, error)
	// StringsFor returns an iterator over strings for the variable, if it accepts string lists.
	StringsFor func(varName string) iter.Seq2[string, error]
	// BoolFor returns the boolean for the variable, if it accepts booleans.
	BoolFor func(varName string) (bool, error)
	// SourceFileFor returns the source file for the variable, if it accepts a file.
	SourceFileFor func(varName string) (fs.SourceFile, error)
	// SourceFilesFor returns an iterator over source files for the variable, if it accepts file lists.
	// TODO: maybe should be (iter.Seq2[fs.SourceFile, error], error)
	// or just return nil iterator if varName doesn't exist?
	// Otherwise, can't easily distinguish between failure iterating next sourcefile and
	// error because varName doesn't exist.
	SourceFilesFor func(varName string) iter.Seq2[fs.SourceFile, error]
	// ResolvedTargetsFor returns an iterator over resolutions for the variable, if it accepts target lists.
	ResolvedTargetsFor func(varName string) iter.Seq2[Resolution, error]
}

// A ResolverFn tries to resolve a target.
// It returns an error instead if processing fails.
type ResolverFn = func(ResolverContext) (ResolutionMetadata, error)

// A Resolution of a target records the actions that a target performs, and any metadata that
// may be relevant to targets waiting for this target to be resolved.
type Resolution struct {
	Actions  []Action
	Label    environment.Label
	Metadata ResolutionMetadata
}

// An Action represents anything a target does that results in build graph outputs.
// This is not to be confused with GN's action() target type.
type Action interface {
	Ins() []fs.SourceFile
}

// Expansions represents expansions to a GN tool call.
// Pointers to the same Expansions object are subject to potential
// deduplication optimizations in the output.
type Expansions struct {
	ExpansionMap map[string]string
	// NOTE: At this time, only a simple map[string]string is stored.
	// Wrapping this map in an named struct is intended to set explicit expectations
	// around what will be done when expansions are shared across multiple tool calls,
	// rather than relying on the happy accident that Go maps are passed by reference.
	// Furthermore, expansions can be quite long, e.g. carrying long lists of compile flags.
	// It may be worthwhile investigating whether alternatives to a simple map[string]string
	// would allow for meaningful optimizations with larger scale repos.
}

// A RunToolAction represents a call to a tool inside the current toolchain.
type RunToolAction struct {
	Tool       string
	Source     fs.SourceFile
	Inputs     []fs.SourceFile
	Output     fs.OutputPath
	Expansions *Expansions
}

func (r RunToolAction) Ins() []fs.SourceFile { return r.Inputs }

// A RunScriptAction represents a script call.
type RunScriptAction struct {
	Script         fs.SourceFile
	Args           []SubstitutionPattern // TODO: port SubstitutionList so validation can be performed.
	Outputs        []fs.OutputPath
	Inputs         []fs.SourceFile
	Depfile        string
	RspfileContent []SubstitutionPattern
}

func (r RunScriptAction) Ins() []fs.SourceFile { return r.Inputs }

// ResolutionMetadata represents metadata provided by target resolvers,
// that dependent target resolvers may access.
// A target resolver must at minimum return its outputs, but can choose to provide
// additional metadata.
type ResolutionMetadata interface {
	// Outputs returns the output(s) from this target.
	Outputs() []fs.OutputPath
}
