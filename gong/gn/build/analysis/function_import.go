// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type importFunction struct{}

func (importFunction) IsTarget() bool { return false }
func (importFunction) HelpShort() string {
	return "import: Import another .gni file."
}
func (importFunction) Help() string {
	return `import: Import another .gni file.

  import("path/to/file.gni")

  Imports the rules and variables from the given file into the current scope.
  By convention, imported files are named with a .gni extension.

  The imported file's execution is cached, so an import of the same file
  multiple times will only process it once.

  The imported file's dependencies are NOT collected in the current scope.
  Only its variables and templates are imported.

  Paths are relative to the current file, or source-absolute.
`
}

func (importFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	if len(args) != 1 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "This function requires a single string argument.",
		}
	}

	argValue, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, err
	}
	path := argValue.RawGNString()

	sourceFile, err := ctx.sourceDir.ResolveRelativeFile(path)
	if err != nil {
		return nil, err
	}

	err = ctx.settings.importManager.DoImport(sourceFile, call, scope, ctx.settings)
	if err != nil {
		return nil, err
	}

	return nil, nil
}
