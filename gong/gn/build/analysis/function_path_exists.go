// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"os"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type pathExistsFunction struct{}

func (pathExistsFunction) HelpShort() string {
	return "path_exists: Returns true if the given path exists."
}

func (pathExistsFunction) Help() string {
	return `path_exists: Returns whether the given path exists.

  path_exists(path)

Examples:
  path_exists("//")  # true
  path_exists("BUILD.gn")  # true
  path_exists("/abs-non-existent")  # false
`
}

func (pathExistsFunction) IsTarget() bool { return false }

func (pathExistsFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 1 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for path_exists. Expected 1.",
		}
	}
	pathVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "path_exists requires a string argument."}
	}

	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	path := pathVal.RawGNString()
	if path == "" {
		return nil, resolve.TypeError{
			Value: args[0],
			Msg:   "Empty file path.",
			Help:  "You can't use empty strings as file paths.",
		}
	}

	var resolvedPath string
	if path[len(path)-1] == '/' {
		sourceDir, err := ctx.sourceDir.ResolveRelativeDir(path)
		if err != nil {
			return nil, err
		}
		resolvedPath = sourceDir.Path()
	} else {
		sourceFile, err := ctx.sourceDir.ResolveRelativeFile(path)
		if err != nil {
			return nil, err
		}
		resolvedPath = sourceFile.Filename()
	}

	systemAbsPath := fs.ResolvePath(resolvedPath, ctx.settings.buildSettings.RootPath)
	_, err = os.Stat(systemAbsPath)
	exists := err == nil

	return resolve.NewOriginlessBooleanValue(exists).CopyWithOrigin(call), nil
}
