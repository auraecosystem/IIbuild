// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninjautil

import (
	"bytes"
	"fmt"
)

// statement is a logical statement in ninja file.
type statement struct {
	pos int // statement position in a file
	t   statementType
	s   int // start position
	v   int // position after keyword, or '='
	e   int // end position
}

type statementType int

const (
	statementNone statementType = iota
	statementVarDecl
	statementPool
	statementPoolVar
	statementRule
	statementRuleVar
	statementBuild
	statementBuildVar
	statementDefault
	statementInclude
	statementSubninja
)

func (s statementType) String() string {
	switch s {
	case statementVarDecl:
		return "var-decl"
	case statementPool:
		return "pool"
	case statementPoolVar:
		return "pool-var"
	case statementRule:
		return "rule"
	case statementRuleVar:
		return "rule-var"
	case statementBuild:
		return "build"
	case statementBuildVar:
		return "build-var"
	case statementDefault:
		return "default"
	case statementInclude:
		return "include"
	case statementSubninja:
		return "subninja"
	}
	return fmt.Sprintf("unknown[%d]", int(s))
}

// isStatement checks buf[i:] is a statement for name, and
// returns position after name (and potentially one separator character) if so.
func isStatement(buf []byte, i int, name []byte) (int, bool) {
	if !bytes.HasPrefix(buf[i:], name) {
		return -1, false
	}
	v := i + len(name)
	// If the next position after `name` contains a valid character, then `name`
	// is just a prefix for a larger word and should not be treated as a
	// statement
	if v < len(buf) && varnameChar.contains(buf[v]) {
		return -1, false
	}
	// Skip one space or tab if present. Do not skip '$', '\n', or '\r' here, as
	// they are part of the statement syntax (e.g. line continuations) that
	// subsequent parsers like parseName need to handle.
	if v < len(buf) && (buf[v] == ' ' || buf[v] == '\t') {
		return v + 1, true
	}
	return v, true
}
