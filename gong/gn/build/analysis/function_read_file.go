// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"encoding/json"
	"fmt"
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
	if strings.HasPrefix(format, "trim ") {
		contentStr = strings.TrimSpace(contentStr)
		format = strings.TrimPrefix(format, "trim ")
	}

	switch format {
	case "":
		return nil, nil
	case "string":
		return resolve.NewOriginlessStringValue(contentStr).CopyWithOrigin(call), nil
	case "list lines":
		lines := strings.Split(contentStr, "\n")
		for i := range lines {
			lines[i] = strings.TrimSpace(lines[i])
		}
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		var listArgs []resolve.Value
		for _, line := range lines {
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
	case "value":
		if len(contentStr) == 0 {
			return nil, nil
		}
		input := syntax.LiteralInput{Bytes: []byte(contentStr), CustomName: path}
		tokens, err := syntax.Tokenize(input)
		if err != nil {
			return nil, err
		}
		ast, err := parse.ParseExpression(tokens)
		if err != nil {
			return nil, err
		}
		exprScope := scope.NewNestedScope()
		val, err := resolve.ExecuteNode(ast, exprScope)
		if err != nil {
			return nil, err
		}
		return val, nil
	case "json":
		return parseJSON(scope, contentStr, call)
	default:
		return nil, resolve.TypeError{Value: args[1], Msg: "Unknown read_file format."}
	}
}

func parseJSON(scope *resolve.Scope, input string, origin parse.Node) (resolve.Value, error) {
	var val any
	d := json.NewDecoder(strings.NewReader(input))
	d.UseNumber()
	if err := d.Decode(&val); err != nil {
		return nil, resolve.TypeError{Value: nil, Msg: fmt.Sprintf("Input is not a valid JSON: %v", err)}
	}
	return convertJSONToValue(scope, val, origin)
}

func convertJSONToValue(scope *resolve.Scope, val any, origin parse.Node) (resolve.Value, error) {
	switch v := val.(type) {
	case nil:
		return nil, resolve.TypeError{Value: nil, Msg: "Null values are not supported."}
	case bool:
		return resolve.NewOriginlessBooleanValue(v).CopyWithOrigin(origin), nil
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			return nil, resolve.TypeError{Value: nil, Msg: fmt.Sprintf("Float numbers are not supported: %s", v.String())}
		}
		return resolve.NewOriginlessIntegerValue(i).CopyWithOrigin(origin), nil
	case string:
		return resolve.NewOriginlessStringValue(v).CopyWithOrigin(origin), nil
	case []any:
		var list []resolve.Value
		for _, item := range v {
			rval, err := convertJSONToValue(scope, item, origin)
			if err != nil {
				return nil, err
			}
			list = append(list, rval)
		}
		return resolve.NewOriginlessListValue(list).CopyWithOrigin(origin), nil
	case map[string]any:
		nestedScope := scope.NewNestedScope()
		for k, item := range v {
			if !isValidIdentifier(k) {
				return nil, resolve.TypeError{Value: nil, Msg: fmt.Sprintf("Invalid identifier %q", k)}
			}
			rval, err := convertJSONToValue(scope, item, origin)
			if err != nil {
				return nil, err
			}
			nestedScope.SetValue(k, rval, origin)
		}
		return resolve.NewScopeValue(nestedScope).CopyWithOrigin(origin), nil
	default:
		return nil, resolve.TypeError{Value: nil, Msg: fmt.Sprintf("Unsupported JSON type: %T", val)}
	}
}

func isValidIdentifier(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i, c := range s {
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
				return false
			}
		}
	}
	return true
}
