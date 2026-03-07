// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"os"
	"path/filepath"
	"strings"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

type readFileFunction struct{}

func (readFileFunction) HelpShort() string {
	return "read_file: Read a file into a variable."
}

func (readFileFunction) Help() string {
	return `read_file: Read a file into a variable.

  read_file(filename, format)

  Reads the file into a variable. The format can be "string", "trim string",
  or "list lines".
`
}

func (readFileFunction) IsTarget() bool { return false }

func (readFileFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for read_file. Expected 2.",
		}
	}

	pathVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "First argument to read_file must be a string."}
	}

	formatVal, err := resolve.AsValue[*resolve.StringValue](args[1])
	if err != nil {
		return nil, resolve.TypeError{Value: args[1], Msg: "Second argument to read_file must be a string."}
	}

	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	path := pathVal.RawGNString()
	sourceFile, err := ctx.sourceDir.ResolveRelativeFile(path)
	if err != nil {
		return nil, err
	}

	systemAbsPath := fs.ResolvePath(sourceFile.Filename(), ctx.settings.buildSettings.RootPath)
	systemAbsPath = filepath.FromSlash(systemAbsPath)
	
	contents, err := os.ReadFile(systemAbsPath)
	if err != nil {
		return nil, err
	}
	contentStr := string(contents)
	
	format := formatVal.RawGNString()
	switch format {
	case "string":
		return resolve.NewOriginlessStringValue(contentStr).CopyWithOrigin(call), nil
	case "trim string":
		return resolve.NewOriginlessStringValue(strings.TrimSpace(contentStr)).CopyWithOrigin(call), nil
	case "list lines":
		lines := strings.Split(contentStr, "\n")
		var listArgs []resolve.Value
		for _, line := range lines {
			// Skip trailing empty line if string ended in newline
			if len(line) == 0 && listArgs != nil && len(lines) == len(listArgs)+1 {
				continue
			}
			listArgs = append(listArgs, resolve.NewOriginlessStringValue(line).CopyWithOrigin(call))
		}
		return resolve.NewOriginlessListValue(listArgs).CopyWithOrigin(call), nil
	case "scope":
		input := syntax.LiteralInput{Bytes: contents, CustomName: path}
		tokens, err := syntax.Tokenize(input)
		if err != nil {
			return nil, err
		}
		ast, err := parse.Parse(tokens)
		if err != nil {
			return nil, err
		}
		readScope := scope.NewNestedScope()
		if _, err := resolve.ExecuteNode(ast, readScope); err != nil {
			return nil, err
		}
		return resolve.NewScopeValue(readScope).CopyWithOrigin(call), nil
	default:
		return nil, resolve.TypeError{Value: args[1], Msg: "Unknown read_file format."}
	}
}
