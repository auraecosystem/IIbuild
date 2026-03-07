// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resolve

import (

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/syntax"
)

// ForeachFunction is a function that iterates over a list.
type ForeachFunction struct{}

func (ForeachFunction) HelpShort() string {
	return "foreach: Iterate over a list."
}
func (ForeachFunction) Help() string {
	return "foreach(<loop_var>, <list>) {\n  <loop contents>\n}"
}
func (ForeachFunction) IsTarget() bool { return false }
func (ForeachFunction) RunNode(scope *Scope, call *parse.FunctionCallNode) (Value, error) {
	if call.Args == nil || len(call.Args.Contents) != 2 {
		return nil, ArgumentCountError{
			OriginFunction: OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for foreach.",
			Help:           "foreach() takes exactly two arguments.",
		}
	}
	if call.Block == nil {
		return nil, TypeError{
			Msg:              "This function call requires a block.",
			Help:             "foreach(a, b) { ... }",
			locationOverride: call.Function.Range().Begin(),
			rangesOverride:   []syntax.LocationRange{call.Function.Range()},
		}
	}

	loopVarNode, ok := call.Args.Contents[0].(*parse.IdentifierNode)
	if !ok {
		return nil, TypeError{
			Msg:              "First argument to foreach must be an identifier.",
			locationOverride: call.Args.Contents[0].LocationRange().Begin(),
			rangesOverride:   []syntax.LocationRange{call.Args.Contents[0].LocationRange()},
		}
	}
	loopVarName := loopVarNode.Value.Value()

	listNodeValue, err := ExecuteNode(call.Args.Contents[1], scope)
	if err != nil {
		return nil, err
	}
	listValue, err := AsValue[*ListValue](listNodeValue)
	if err != nil {
		return nil, err
	}

	oldRecord, hasOld := scope.values[loopVarName]

	for _, item := range listValue.list {
		scope.SetValue(loopVarName, item, loopVarNode)
		_, err := ExecuteNode(call.Block, scope)
		if err != nil {
			return nil, err
		}
	}

	if hasOld {
		scope.values[loopVarName] = oldRecord
	} else {
		delete(scope.values, loopVarName)
	}

	return nil, nil
}
