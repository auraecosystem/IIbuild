// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type writeFileFunction struct{}

func (writeFileFunction) HelpShort() string {
	return "write_file: Write a file to disk."
}

func (writeFileFunction) Help() string {
	return `write_file: Write a file to disk.

  write_file(filename, data, output_conversion = "")

  If data is a list, the list will be written one-item-per-line with no quoting
  or brackets.

  If the file exists and the contents are identical to that being written, the
  file will not be updated. This will prevent unnecessary rebuilds of targets
  that depend on this file.

  Arguments

    filename
        Filename to write. This must be within the output directory.

    data
        The list or string to write.

    output_conversion
      Controls how the output is written. See "gn help io_conversion".
`
}

func (writeFileFunction) IsTarget() bool { return false }

func (writeFileFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 2 && len(args) != 3 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for write_file. Expected 2 or 3.",
		}
	}

	pathVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "First argument to write_file must be a string."}
	}

	dataVal := args[1]

	conversion := ""
	if len(args) == 3 {
		conversionVal, err := resolve.AsValue[*resolve.StringValue](args[2])
		if err != nil {
			return nil, resolve.TypeError{Value: args[2], Msg: "Third argument to write_file must be a string."}
		}
		conversion = conversionVal.RawGNString()
	}

	// Validate conversion.
	switch conversion {
	case "", "list lines", "string", "value", "json", "scope":
		// valid
	default:
		return nil, resolve.TypeError{
			Value: args[2],
			Msg:   fmt.Sprintf("Not a valid output_conversion: %q.", conversion),
		}
	}

	// Validate data compatibility with conversion.
	if conversion == "list lines" {
		if _, ok := dataVal.(*resolve.ListValue); !ok {
			return nil, resolve.TypeError{
				Value: args[1],
				Msg:   "Value is not a list for list lines conversion.",
			}
		}
	}
	if conversion == "scope" {
		if _, ok := dataVal.(*resolve.ScopeValue); !ok {
			return nil, resolve.TypeError{
				Value: args[1],
				Msg:   "Value is not a scope for scope conversion.",
			}
		}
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

	buildDir := ctx.settings.buildSettings.BuildDir
	if !strings.HasPrefix(sourceFile.Filename(), buildDir.Path()) {
		return nil, resolve.TypeError{
			Value: args[0],
			Msg:   fmt.Sprintf("File %q is not inside output directory %q.", path, buildDir.Path()),
		}
	}

	systemAbsPath := fs.ResolvePath(sourceFile.Filename(), ctx.settings.buildSettings.RootPath)
	systemAbsPath = filepath.FromSlash(systemAbsPath)

	outputStr, err := convertValueToOutput(dataVal, conversion)
	if err != nil {
		return nil, resolve.TypeError{
			Value: args[1],
			Msg:   fmt.Sprintf("Failed to convert value to output: %v", err),
		}
	}

	writeNeeded := true
	if existingBytes, err := os.ReadFile(systemAbsPath); err == nil {
		if string(existingBytes) == outputStr {
			writeNeeded = false
		}
	}

	if writeNeeded {
		if err := os.MkdirAll(filepath.Dir(systemAbsPath), 0755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(systemAbsPath, []byte(outputStr), 0644); err != nil {
			return nil, err
		}
	}

	return nil, nil
}
