// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resolve

import (
	"fmt"
	"iter"
	"strings"

	"go.starlark.net/starlark"

	"go.chromium.org/build/gong/gn/parse"
)

// ScopeValue represents a GN scope.
type ScopeValue struct {
	origin parse.Node
	scope  *Scope
}

// NewScopeValue returns a ScopeValue with no origin.
// Useful for built-in functions returning scopes.
func NewScopeValue(s *Scope) *ScopeValue {
	return &ScopeValue{scope: s}
}

// Scope returns the underlying GN scope.
func (v *ScopeValue) Scope() *Scope {
	return v.scope
}

// OriginNode returns the node that made this. May be nil.
func (v *ScopeValue) OriginNode() parse.Node {
	return v.origin
}

func (v *ScopeValue) setOrigin(origin parse.Node) {
	v.origin = origin
}

// CopyWithOrigin performs a shallow copy of the value with a new origin.
func (v *ScopeValue) CopyWithOrigin(origin parse.Node) Value {
	return &ScopeValue{
		origin: origin,
		scope:  v.scope, // Shallow copy: points to the same underlying Scope
	}
}

// Clone performs a deep copy of the value.
func (v *ScopeValue) Clone() Value {
	if v.scope == nil {
		return &ScopeValue{origin: v.origin, scope: nil}
	}
	return &ScopeValue{
		origin: v.origin,
		scope:  v.scope.Clone(v.scope.parent),
	}
}

func (v *ScopeValue) valueType() ValueType {
	return ValueTypeScope
}

func (v *ScopeValue) Equal(other Value) bool {
	otherScope, ok := other.(*ScopeValue)
	if !ok {
		return false
	}
	return v.scope.checkCurrentScopeValuesEqual(otherScope.scope)
}

// RawGNString returns a GN-like stringification of the value.
func (v *ScopeValue) RawGNString() string {
	if !v.scope.HasValues() {
		return "{ }"
	}
	var sb strings.Builder
	sb.WriteString("{\n")
	for ident, value := range v.scope.valuesInCurrentScope() {
		fmt.Fprintf(&sb, "  %s = %s\n", ident, GNLiteralRvalue(value))
	}
	sb.WriteString("}")
	return sb.String()
}

// Values returns an iterator over the values in the current scope.
func (v *ScopeValue) Values() iter.Seq2[string, Value] {
	return v.scope.valuesInCurrentScope()
}

// starlark.Value interface.

func (v ScopeValue) String() string        { return "<gnscope>" }
func (v ScopeValue) Type() string          { return "gnscope" }
func (ScopeValue) Freeze()                 {} // GN scopes are not mutable from Starlark.
func (v ScopeValue) Truth() starlark.Bool  { return starlark.Bool(v.scope.HasValues()) }
func (v ScopeValue) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: gnscope") }
