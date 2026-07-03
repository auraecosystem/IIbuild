// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package artifact provides the build-artifact type: a canonical path
// plus the declared file-or-directory kind.
//
// An Artifact is a build-graph declaration: the kind the ninja graph
// and the rule config assert for an output or input (a trailing slash
// declares a directory). It lives in a leaf package so storage layers
// (hashfs) can consume typed artifacts without importing the build
// layers that declare them.
package artifact

import (
	"strings"

	"go.chromium.org/build/siso/path"
)

// Artifact is a build target: a path.Path plus its declared kind (file or
// directory). Ninja files, the ninja log, and starlark config declare a
// directory artifact with a trailing slash ("gen/"); Artifact carries the
// kind as a field so internal code never sniffs or re-appends the
// slash. The slash form exists only at those external contracts,
// produced by String and consumed by Parse.
//
// Artifact identity for maps and lookups is the canonical path.Path: a
// directory artifact and a file artifact naming the same path refer to the
// same filesystem entry. Key maps on path.Path(), not on Artifact itself; a
// Artifact-keyed map silently treats "gen" and "gen/" as distinct
// entries, which is the store-vs-load mismatch class this type exists
// to eliminate. A map that is intentionally kind-sensitive must say so
// at its declaration.
type Artifact struct {
	path path.Path
	dir  bool
}

// File returns a file artifact for the clean path p.
func File(p path.Path) Artifact {
	return Artifact{path: p}
}

// Dir returns a directory artifact for the clean path p.
func Dir(p path.Path) Artifact {
	return Artifact{path: p, dir: true}
}

// Parse converts the external string form into a Artifact: a
// trailing slash declares a directory artifact ("gen/" becomes the
// directory "gen"); anything else is a file artifact. The path component
// is normalized with New, so un-cleaned input ("out//gen/") is
// tolerated. A bare "/" is the root path, not a directory declaration.
func Parse(s string) Artifact {
	if rest, ok := strings.CutSuffix(s, "/"); ok && rest != "" {
		return Artifact{path: path.New(rest), dir: true}
	}
	return Artifact{path: path.New(s)}
}

// Path returns the canonical path of the target: clean, forward-slash,
// no trailing slash. This is the identity form for map keys and hashfs
// lookups, where a directory artifact and a plain path naming the same
// entry compare equal.
func (t Artifact) Path() path.Path {
	return t.path
}

// IsDir reports whether the target is declared as a directory. It
// reflects the declaration (the ninja trailing slash or an explicit
// Dir construction), not the state of the filesystem.
func (t Artifact) IsDir() bool {
	return t.dir
}

// String returns the external form: the canonical path with a trailing
// slash re-appended for a directory artifact. This is the ninja and
// ninja-log representation and the display form. Parse inverts it.
func (t Artifact) String() string {
	if t.dir {
		return string(t.path) + "/"
	}
	return string(t.path)
}

// Files wraps each clean path as a file artifact, preserving order.
// Use it where the inputs are known files: a file artifact names a single
// entry and is never expanded into a directory tree.
func Files(ps []path.Path) []Artifact {
	ts := make([]Artifact, len(ps))
	for i, p := range ps {
		ts[i] = File(p)
	}
	return ts
}

// ParseAll converts each external string form into a Artifact with
// Parse, preserving order: a trailing slash declares a directory
// target, anything else a file artifact. Use it where the inputs may still
// carry the slash-encoded directory convention (ninja/starlark string
// values that have not yet been typed).
func ParseAll(ss []string) []Artifact {
	ts := make([]Artifact, len(ss))
	for i, s := range ss {
		ts[i] = Parse(s)
	}
	return ts
}
