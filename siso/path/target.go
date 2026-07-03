// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package path

import "strings"

// Target is a build target: a Path plus its declared kind (file or
// directory). Ninja files, the ninja log, and starlark config declare a
// directory target with a trailing slash ("gen/"); Target carries the
// kind as a field so internal code never sniffs or re-appends the
// slash. The slash form exists only at those external contracts,
// produced by String and consumed by ParseTarget.
//
// Target identity for maps and lookups is the canonical Path: a
// directory target and a file target naming the same path refer to the
// same filesystem entry. Key maps on Path(), not on Target itself; a
// Target-keyed map silently treats "gen" and "gen/" as distinct
// entries, which is the store-vs-load mismatch class this type exists
// to eliminate. A map that is intentionally kind-sensitive must say so
// at its declaration.
type Target struct {
	path Path
	dir  bool
}

// FileTarget returns a file target for the clean path p.
func FileTarget(p Path) Target {
	return Target{path: p}
}

// DirTarget returns a directory target for the clean path p.
func DirTarget(p Path) Target {
	return Target{path: p, dir: true}
}

// ParseTarget converts the external string form into a Target: a
// trailing slash declares a directory target ("gen/" becomes the
// directory "gen"); anything else is a file target. The path component
// is normalized with New, so un-cleaned input ("out//gen/") is
// tolerated. A bare "/" is the root path, not a directory declaration.
func ParseTarget(s string) Target {
	if rest, ok := strings.CutSuffix(s, "/"); ok && rest != "" {
		return Target{path: New(rest), dir: true}
	}
	return Target{path: New(s)}
}

// Path returns the canonical path of the target: clean, forward-slash,
// no trailing slash. This is the identity form for map keys and hashfs
// lookups, where a directory target and a plain path naming the same
// entry compare equal.
func (t Target) Path() Path {
	return t.path
}

// IsDir reports whether the target is declared as a directory. It
// reflects the declaration (the ninja trailing slash or an explicit
// DirTarget construction), not the state of the filesystem.
func (t Target) IsDir() bool {
	return t.dir
}

// String returns the external form: the canonical path with a trailing
// slash re-appended for a directory target. This is the ninja and
// ninja-log representation and the display form. ParseTarget inverts it.
func (t Target) String() string {
	if t.dir {
		return string(t.path) + "/"
	}
	return string(t.path)
}

// FileTargets wraps each clean path as a file target, preserving order.
// Use it where the inputs are known files: a file target names a single
// entry and is never expanded into a directory tree.
func FileTargets(ps []Path) []Target {
	ts := make([]Target, len(ps))
	for i, p := range ps {
		ts[i] = FileTarget(p)
	}
	return ts
}

// ParseTargets converts each external string form into a Target with
// ParseTarget, preserving order: a trailing slash declares a directory
// target, anything else a file target. Use it where the inputs may still
// carry the slash-encoded directory convention (ninja/starlark string
// values that have not yet been typed).
func ParseTargets(ss []string) []Target {
	ts := make([]Target, len(ss))
	for i, s := range ss {
		ts[i] = ParseTarget(s)
	}
	return ts
}
