// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resolve

import (
	"go.chromium.org/build/gong/gn/parse"
)

// DefinedFunction is a function that checks if an identifier is defined.
type DefinedFunction struct{}

func (DefinedFunction) HelpShort() string {
	return "defined: Returns whether an identifier is defined."
}
func (DefinedFunction) Help() string {
	return "defined(foo)\n\n  Returns true if the given identifier is defined."
}
func (DefinedFunction) IsTarget() bool { return false }
func (DefinedFunction) RunNode(scope *Scope, call *parse.FunctionCallNode) (Value, error) {
	if call.Args == nil || len(call.Args.Contents) != 1 {
		return nil, ArgumentCountError{
			OriginFunction: OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for defined.",
			Help:           "defined() takes exactly one argument.",
		}
	}

	arg := call.Args.Contents[0]
	switch n := arg.(type) {
	case *parse.IdentifierNode:
		val := scope.Value(n.Value.Value(), true)
		return &BooleanValue{origin: call, value: val != nil}, nil
	case *parse.AccessorNode:
		if n.Member != nil {
			baseVal := scope.Value(n.Base.Value(), true)
			if baseVal != nil {
				if scopeVal, ok := baseVal.(*ScopeValue); ok {
					return &BooleanValue{origin: call, value: scopeVal.scope.Value(n.Member.Value.Value(), true) != nil}, nil
				}
			}
		} else if n.Subscript != nil {
			baseVal := scope.Value(n.Base.Value(), true)
			if baseVal != nil {
				if listVal, ok := baseVal.(*ListValue); ok {
					// Need to evaluate the subscript!
					indexVal, err := ExecuteNode(n.Subscript, scope)
					if err != nil {
						// Wait, if subscript evaluation fails, GN throws an error
						return nil, err
					}
					if indexInt, ok := indexVal.(*IntegerValue); ok {
						return &BooleanValue{origin: call, value: indexInt.value >= 0 && indexInt.value < int64(len(listVal.list))}, nil
					}
				} else if scopeVal, ok := baseVal.(*ScopeValue); ok {
					indexVal, err := ExecuteNode(n.Subscript, scope)
					if err != nil {
						return nil, err
					}
					if indexStr, ok := indexVal.(*StringValue); ok {
						return &BooleanValue{origin: call, value: scopeVal.scope.Value(indexStr.value, true) != nil}, nil
					}
				}
			}
		}
		return &BooleanValue{origin: call, value: false}, nil
	default:
		return nil, ASTError{
			OriginNode: parse.OriginNode{Node: n},
			details:    "Argument to defined() must be an identifier or accessor.",
		}
	}
}
