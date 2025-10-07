// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

// FunctionMap returns a map of GN buildfile functions to their implementations.
func FunctionMap(buildSettings *BuildSettings) map[string]resolve.FunctionInfo {
	return map[string]resolve.FunctionInfo{
		"assert":      &assertFunction{},
		"rebase_path": &rebasePathFunction{buildSettings: buildSettings},
	}
}

// assertFunction wraps resolve.AssertFunction, overriding the documentation with GN specific text.
type assertFunction struct {
	resolve.AssertFunction
}

func (assertFunction) HelpShort() string {
	return "assert: Assert an expression is true at generation time."
}
func (assertFunction) Help() string {
	return `assert(<condition> [, <error string>])

  If the condition is false, the build will fail with an error. If the
  optional second argument is provided, that string will be printed
  with the error message.`
}
func (assertFunction) IsTarget() bool { return false }
func (f *assertFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return f.AssertFunction.Run(scope, call, args)
}
