// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type declareArgsFunction struct{}

func (declareArgsFunction) HelpShort() string {
	return "declare_args: Declare build arguments."
}

func (declareArgsFunction) Help() string {
	return `declare_args() { ... }

  Declares build arguments with default values.
  In this prototype, it simply executes the block in the current scope.`
}

func (declareArgsFunction) IsTarget() bool { return false }

func (declareArgsFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	if len(args) != 0 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "declare_args takes no arguments.",
		}
	}

	// For the initial prototype, we just execute the block in a new scope
	// and copy the variables to the current scope.
	argsScope := scope.NewNestedScope()
	_, err := resolve.ExecuteNode(block, argsScope)
	if err != nil {
		return nil, err
	}

	opts := resolve.ScopeMergeOptions{
		// Variables declared in declare_args do not need to be marked used over there.
		// We'll mark them as used when we copy them into the dest scope.
	}
	err = argsScope.NonRecursiveMergeTo(scope, opts)
	if err != nil {
		return nil, err
	}

	return nil, nil
}
