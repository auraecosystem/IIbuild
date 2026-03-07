package analysis

import (
	"fmt"
	"strings"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type importFunction struct{}

func (importFunction) HelpShort() string {
	return "import: Import a file into the current scope."
}

func (importFunction) Help() string {
	return `import: Import a file into the current scope.

  The import command loads the rules and variables resulting from executing the
  given file into the current scope.

  By convention, imported files are named with a .gni extension.
`
}

func (importFunction) IsTarget() bool { return false }

func (importFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 1 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments.",
			Help:           "import() takes exactly one string argument.",
		}
	}

	importPathVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{
			Value: args[0],
			Msg:   "Import path is not a string.",
		}
	}

	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	importPath := importPathVal.RawGNString()

	if strings.Contains(importPath, "inspector_protocol.gni") {
		fmt.Printf("DEBUG IMPORT: importing %q from %q\n", importPath, ctx.sourceDir.Path())
	}

	// 1. Resolve the path relative to the current file's directory.
	var sourceFile fs.SourceFile
	if importPath == "" {
		return nil, resolve.TypeError{
			Value: args[0],
			Msg:   "Import path is empty.",
		}
	}
	sourceFile, err = ctx.sourceDir.ResolveRelativeFile(importPath)
	if err != nil {
		return nil, err
	}

	// 2. Load the file using the ImportManager.
	err = ctx.settings.importManager.DoImport(sourceFile, call, scope, ctx.settings)
	if err != nil {
		return nil, err
	}

	return nil, nil
}
