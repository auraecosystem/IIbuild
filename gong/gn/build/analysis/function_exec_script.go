// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

type execScriptFunction struct{}

func (execScriptFunction) HelpShort() string {
	return "exec_script: Synchronously run a script and return the output."
}

func (execScriptFunction) Help() string {
	return `exec_script: Synchronously run a script and return the output.

  exec_script(filename, 
              arguments = [], 
              value_type = "", 
              file_dependencies = [])
`
}

func (execScriptFunction) IsTarget() bool { return false }

func (execScriptFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) < 1 || len(args) > 4 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for exec_script. Expected 1 to 4.",
		}
	}

	pathVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "First argument to exec_script must be a string."}
	}

	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	path := pathVal.RawGNString()
	var systemAbsPath string
	if strings.HasPrefix(path, "//") {
		systemAbsPath = filepath.Join(ctx.settings.buildSettings.RootPath, path[2:])
	} else {
		sourceFile, err := ctx.sourceDir.ResolveRelativeFile(path)
		if err != nil {
			return nil, err
		}
		systemAbsPath = filepath.Join(ctx.settings.buildSettings.RootPath, sourceFile.Filename())
	}
	systemAbsPath = filepath.FromSlash(systemAbsPath)
	fmt.Printf("DEBUG exec_script: systemAbsPath=%q\n", systemAbsPath)

	var cmdArgs []string
	if len(args) >= 2 {
		listVal, err := resolve.AsValue[*resolve.ListValue](args[1])
		if err != nil {
			return nil, resolve.TypeError{Value: args[1], Msg: "Second argument to exec_script must be a list."}
		}
		for argVal := range listVal.Values() {
			strVal, err := resolve.AsValue[*resolve.StringValue](argVal)
			if err != nil {
				return nil, resolve.TypeError{Value: argVal, Msg: "Arguments in list must be strings."}
			}
			cmdArgs = append(cmdArgs, strVal.RawGNString())
		}
	}

	valueType := "string"
	if len(args) >= 3 {
		typeVal, err := resolve.AsValue[*resolve.StringValue](args[2])
		if err != nil {
			return nil, resolve.TypeError{Value: args[2], Msg: "Third argument to exec_script must be a string."}
		}
		valueType = typeVal.RawGNString()
	}

	pythonPath := "python3"
	if ctx.settings.buildSettings.PythonPath != "" {
		pythonPath = ctx.settings.buildSettings.PythonPath
	}
	execCmd := exec.Command(pythonPath, append([]string{systemAbsPath}, cmdArgs...)...)

	// Set the working directory to the root build dir so that rebase_path matches.
	execCmd.Dir = filepath.FromSlash(fs.ResolvePath(ctx.settings.buildSettings.BuildDir.Path(), ctx.settings.buildSettings.RootPath))

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	execCmd.Stdout = &stdout
	execCmd.Stderr = &stderr

	err = execCmd.Run()
	if err != nil {
		return nil, fmt.Errorf("exec_script failed: %w\nCommand: %s\nStderr:\n%s", err, execCmd.String(), stderr.String())
	}

	contentStr := stdout.String()

	switch valueType {
	case "string":
		return resolve.NewOriginlessStringValue(contentStr).CopyWithOrigin(call), nil
	case "trim string":
		return resolve.NewOriginlessStringValue(strings.TrimSpace(contentStr)).CopyWithOrigin(call), nil
	case "list lines":
		lines := strings.Split(contentStr, "\n")
		var listArgs []resolve.Value
		for _, line := range lines {
			if len(line) == 0 && listArgs != nil && len(lines) == len(listArgs)+1 {
				continue
			}
			listArgs = append(listArgs, resolve.NewOriginlessStringValue(line).CopyWithOrigin(call))
		}
		return resolve.NewOriginlessListValue(listArgs).CopyWithOrigin(call), nil
	case "scope", "trim scope":
		if valueType == "trim scope" {
			contentStr = strings.TrimSpace(contentStr)
		}
		tokens, err := syntax.Tokenize(syntax.LiteralInput{Bytes: []byte(contentStr)})
		if err != nil {
			return nil, fmt.Errorf("failed to tokenize exec_script output: %v", err)
		}
		root, err := parse.Parse(tokens)
		if err != nil {
			return nil, fmt.Errorf("failed to parse exec_script output: %v", err)
		}

		newScope := scope.NewNestedScope()
		_, err = resolve.ExecuteNode(root, newScope)
		if err != nil {
			return nil, fmt.Errorf("failed to execute exec_script output: %v", err)
		}
		return resolve.NewScopeValue(newScope).CopyWithOrigin(call), nil
	case "value":
		tokens, err := syntax.Tokenize(syntax.LiteralInput{Bytes: []byte(contentStr)})
		if err != nil {
			return nil, fmt.Errorf("failed to tokenize exec_script output: %v", err)
		}
		root, err := parse.ParseExpression(tokens)
		if err != nil {
			return nil, fmt.Errorf("failed to parse exec_script expression: %v\nOutput: %s", err, contentStr)
		}

		val, err := resolve.ExecuteNode(root, scope.NewNestedScope())
		if err != nil {
			return nil, fmt.Errorf("failed to execute exec_script expression: %v", err)
		}
		return val.CopyWithOrigin(call), nil
	default:
		return nil, resolve.TypeError{Value: args[2], Msg: "Unknown exec_script format: " + valueType}
	}
}
