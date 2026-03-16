// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"path/filepath"
	"strings"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

// We want the output to match the input in terms of ending in a slash or not.
// Through all the transformations, these can get added or removed in various
// cases.
func makeSlashEndingMatchInput(input string, output *string) {
	if strings.HasSuffix(input, "/") {
		if !strings.HasSuffix(*output, "/") { // Preserve same slash type as input.
			*output = *output + string(input[len(input)-1])
		}
	} else {
		if strings.HasSuffix(*output, "/") {
			*output = (*output)[:len(*output)-1]
		}
	}
}

// Returns true if the given value looks like a directory, otherwise we'll
// assume it's a file.
func valueLooksLikeDir(value string) bool {
	if value == "" {
		return true
	}

	// Count the number of dots at the end of the string.
	numDots := 0
	valLen := len(value)
	for numDots < valLen && value[valLen-numDots-1] == '.' {
		numDots++
	}

	if numDots == valLen {
		return true // String is all dots.
	}

	// String is a slash followed by 0 or more dots.
	// We only check for forward slash because Gong/GN paths use forward slashes.
	if value[valLen-numDots-1] == '/' {
		return true
	}

	return false
}

func convertOneToSystemAbsolute(ctx *scopeContext, call *parse.FunctionCallNode, input string, fromDir fs.SourceDir) (resolve.Value, error) {
	looksLikeDir := valueLooksLikeDir(input)

	var systemPath string
	if looksLikeDir {
		resolvedDir, err := fromDir.ResolveRelativeDir(input)
		if err != nil {
			return nil, err
		}
		systemPath = filepath.ToSlash(filepath.Join(ctx.settings.buildSettings.RootPath, resolvedDir.Path()))
	} else {
		resolvedFile, err := fromDir.ResolveRelativeFile(input)
		if err != nil {
			return nil, err
		}
		systemPath = filepath.ToSlash(filepath.Join(ctx.settings.buildSettings.RootPath, resolvedFile.Filename()))
	}

	makeSlashEndingMatchInput(input, &systemPath)
	return resolve.NewStringValueAt(call, systemPath), nil
}

func convertOneToRelativePath(ctx *scopeContext, call *parse.FunctionCallNode, input string, fromDir fs.SourceDir, destDir fs.SourceDir) (resolve.Value, error) {
	looksLikeDir := valueLooksLikeDir(input)

	var result string
	if looksLikeDir {
		resolvedDir, err := fromDir.ResolveRelativeDir(input)
		if err != nil {
			return nil, err
		}
		result, err = fs.RebasePath(resolvedDir.Path(), destDir, ctx.settings.buildSettings.RootPath)
		if err != nil {
			return nil, err
		}
		makeSlashEndingMatchInput(input, &result)
	} else {
		resolvedFile, err := fromDir.ResolveRelativeFile(input)
		if err != nil {
			return nil, err
		}
		result, err = fs.RebasePath(resolvedFile.Filename(), destDir, ctx.settings.buildSettings.RootPath)
		if err != nil {
			return nil, err
		}
	}

	return resolve.NewStringValueAt(call, result), nil
}

type rebasePathFunction struct{}

func (rebasePathFunction) IsTarget() bool { return false }
func (rebasePathFunction) HelpShort() string {
	return "rebase_path: Rebase a file or directory to another location."
}
func (rebasePathFunction) Help() string {
	return `rebase_path: Rebase a file or directory to another location.

  converted = rebase_path(input,
                          new_base = "",
                          current_base = ".")

  Takes a string argument representing a file name, or a list of such strings
  and converts it/them to be relative to a different base directory.

  When invoking the compiler or scripts, GN will automatically convert sources
  and include directories to be relative to the build directory. However, if
  you're passing files directly in the "args" array or doing other manual
  manipulations where GN doesn't know something is a file name, you will need
  to convert paths to be relative to what your tool is expecting.

  The common case is to use this to convert paths relative to the current
  directory to be relative to the build directory (which will be the current
  directory when executing scripts).

  If you want to convert a file path to be source-absolute (that is, beginning
  with a double slash like "//foo/bar"), you should use the get_path_info()
  function. This function won't work because it will always make relative
  paths, and it needs to support making paths relative to the source root, so
  it can't also generate source-absolute paths without more special-cases.

Arguments

  input
      A string or list of strings representing file or directory names. These
      can be relative paths ("foo/bar.txt"), system absolute paths
      ("/foo/bar.txt"), or source absolute paths ("//foo/bar.txt").

  new_base
      The directory to convert the paths to be relative to. This can be an
      absolute path or a relative path (which will be treated as being relative
      to the current BUILD-file's directory).

      As a special case, if new_base is the empty string (the default), all
      paths will be converted to system-absolute native style paths with system
      path separators. This is useful for invoking external programs.

  current_base
      Directory representing the base for relative paths in the input. If this
      is not an absolute path, it will be treated as being relative to the
      current build file. Use "." (the default) to convert paths from the
      current BUILD-file's directory.

Return value

  The return value will be the same type as the input value (either a string or
  a list of strings). All relative and source-absolute file names will be
  converted to be relative to the requested output System-absolute paths will
  be unchanged.

  Whether an output path will end in a slash will match whether the
  corresponding input path ends in a slash. It will return "." or "./"
  (depending on whether the input ends in a slash) to avoid returning empty
  strings. This means if you want a root path ("//" or "/") not ending in a
  slash, you can add a dot ("//.").

Example

  # Convert a file in the current directory to be relative to the build
  # directory (the current dir when executing compilers and scripts).
  foo = rebase_path("myfile.txt", root_build_dir)
  # might produce "../../project/myfile.txt".

  # Convert a file to be system absolute:
  foo = rebase_path("myfile.txt")
  # Might produce "D:\\source\\project\\myfile.txt" on Windows or
  # "/home/you/source/project/myfile.txt" on Linux.

  # Typical usage for converting to the build directory for a script.
  action("myscript") {
    # Don't convert sources, GN will automatically convert these to be relative
    # to the build directory when it constructs the command line for your
    # script.
    sources = [ "foo.txt", "bar.txt" ]

    # Extra file args passed manually need to be explicitly converted
    # to be relative to the build directory:
    args = [
      "--data",
      rebase_path("//mything/data/input.dat", root_build_dir),
      "--rel",
      rebase_path("relative_path.txt", root_build_dir)
    ] + rebase_path(sources, root_build_dir)
  }
`
}

func (rebasePathFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	if len(args) < 1 || len(args) > 3 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong # of arguments for rebase_path.",
		}
	}

	// To path.
	convertToSystemAbsolute := true
	var toDir fs.SourceDir
	currentDir := ctx.sourceDir
	if len(args) > 1 {
		val, err := resolve.AsValue[*resolve.StringValue](args[1])
		if err != nil {
			return nil, err
		}
		newBase := val.RawGNString()
		if newBase != "" {
			toDir, err = currentDir.ResolveRelativeDir(newBase)
			if err != nil {
				return nil, err
			}
			convertToSystemAbsolute = false
		}
	}

	// From path.
	var fromDir fs.SourceDir
	if len(args) > 2 {
		val, err := resolve.AsValue[*resolve.StringValue](args[2])
		if err != nil {
			return nil, err
		}
		fromDir, err = currentDir.ResolveRelativeDir(val.RawGNString())
		if err != nil {
			return nil, err
		}
	} else {
		fromDir = currentDir
	}

	switch v := args[0].(type) {
	case *resolve.ListValue:
		listResult := []resolve.Value{}
		for item := range v.Values() {
			sv, err := resolve.AsValue[*resolve.StringValue](item)
			if err != nil {
				return nil, err
			}
			
			var res resolve.Value
			if convertToSystemAbsolute {
				res, err = convertOneToSystemAbsolute(ctx, call, sv.RawGNString(), fromDir)
			} else {
				res, err = convertOneToRelativePath(ctx, call, sv.RawGNString(), fromDir, toDir)
			}
			
			if err != nil {
				return nil, err
			}
			listResult = append(listResult, res)
		}
		// TODO: Implement NewListValueAt to attach origin to list values if needed.
		return resolve.NewOriginlessListValue(listResult), nil

	case *resolve.StringValue:
		if convertToSystemAbsolute {
			return convertOneToSystemAbsolute(ctx, call, v.RawGNString(), fromDir)
		}
		return convertOneToRelativePath(ctx, call, v.RawGNString(), fromDir, toDir)

	default:
		return nil, resolve.TypeError{
			Value: v,
			Msg:   "rebase_path requires a list or a string.",
		}
	}
}
