// Copyright 2026 The Chromium Authors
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

	argsScope := scope.NewNestedScope()
	_, err := resolve.ExecuteNode(block, argsScope)
	if err != nil {
		return nil, err
	}

	ctx, _ := contextFromScope(scope)
	for currentName, rec := range argsScope.ValuesInCurrentScope() {
		// Use Value(..., true) to see if it's defined in the base config (e.g. toolchain_args)
		if scope.Value(currentName, true) == nil {
			var val resolve.Value
			// Use DefaultArgs from build settings (e.g. gn args)
			if ctx != nil && ctx.settings != nil && ctx.settings.buildSettings != nil && ctx.settings.buildSettings.DefaultArgs != nil {
				val = ctx.settings.buildSettings.DefaultArgs[currentName]
			}
			if val == nil {
				val = rec
			}
			// Set it in the base config scope so it's available globally.
			ctx.settings.baseConfig.SetValue(currentName, val, call)
		}
	}

	return nil, nil
}
