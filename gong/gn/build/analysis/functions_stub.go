// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"
	"strings"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type writeFileFunction struct{}

func (writeFileFunction) HelpShort() string { return "write_file: Stub." }
func (writeFileFunction) Help() string      { return "Stub for write_file." }
func (writeFileFunction) IsTarget() bool    { return false }
func (writeFileFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	// Returns none
	return nil, nil
}

type processFileTemplateFunction struct{}

func (processFileTemplateFunction) HelpShort() string { return "process_file_template: Stub." }
func (processFileTemplateFunction) Help() string      { return "Stub for process_file_template." }
func (processFileTemplateFunction) IsTarget() bool    { return false }
func (processFileTemplateFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return &resolve.ListValue{}, nil
}

type getenvFunction struct{}

func (getenvFunction) HelpShort() string { return "getenv: Stub." }
func (getenvFunction) Help() string      { return "Stub for getenv." }
func (getenvFunction) IsTarget() bool    { return false }
func (getenvFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return &resolve.StringValue{}, nil
}



type getPathInfoFunction struct{}

func (getPathInfoFunction) HelpShort() string { return "get_path_info: Stub." }
func (getPathInfoFunction) Help() string      { return "Stub for get_path_info." }
func (getPathInfoFunction) IsTarget() bool    { return false }
func (getPathInfoFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for get_path_info.",
		}
	}
	whatVal, err := resolve.AsValue[*resolve.StringValue](args[1])
	if err != nil {
		return nil, err
	}
	what := whatVal.RawGNString()
	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	getOnePathInfo := func(path string) (string, error) {
		switch what {
		case "abspath":
			// Very rudimentary abspath stub
			if len(path) > 2 && path[:2] == "//" {
				return path, nil
			}
			var rebased string
			if strings.HasSuffix(path, "/") {
				sourceDir, err := ctx.sourceDir.ResolveRelativeDir(path)
				if err != nil {
					return "", err
				}
				rebased = sourceDir.Path()
			} else {
				sourceFile, err := ctx.sourceDir.ResolveRelativeFile(path)
				if err != nil {
					return "", err
				}
				rebased = sourceFile.Filename()
			}
			return rebased, nil
	
		case "name":
			return "stub_name", nil
		case "dir":
			return "stub_dir", nil
		case "out_dir":
			return "//out/Default", nil
		case "gen_dir":
			return "//out/Default/gen", nil
		default:
			return path, nil
		}
	}

	switch v := args[0].(type) {
	case *resolve.ListValue:
		var items []resolve.Value
		for item := range v.Values() {
			itemStr, err := resolve.AsValue[*resolve.StringValue](item)
			if err != nil {
				return nil, err
			}
			res, err := getOnePathInfo(itemStr.RawGNString())
			if err != nil {
				return nil, err
			}
			items = append(items, resolve.NewOriginlessStringValue(res))
		}
		return resolve.NewOriginlessListValue(items), nil

	case *resolve.StringValue:
		res, err := getOnePathInfo(v.RawGNString())
		if err != nil {
			return nil, err
		}
		return resolve.NewOriginlessStringValue(res), nil

	default:
		return nil, resolve.TypeError{
			Value: args[0],
			Msg:   "get_path_info requires a string or list of strings.",
		}
	}
}

type getLabelInfoFunction struct{}

func (getLabelInfoFunction) HelpShort() string { return "get_label_info: Stub." }
func (getLabelInfoFunction) Help() string      { return "Stub for get_label_info." }
func (getLabelInfoFunction) IsTarget() bool    { return false }
func (getLabelInfoFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for get_label_info.",
		}
	}
	whatVal, err := resolve.AsValue[*resolve.StringValue](args[1])
	if err != nil {
		return nil, err
	}
	what := whatVal.RawGNString()

	switch what {
	case "name":
		return resolve.NewOriginlessStringValue("stub_name"), nil
	case "dir":
		return resolve.NewOriginlessStringValue("stub_dir"), nil
	case "root_out_dir":
		return resolve.NewOriginlessStringValue("//out/Default"), nil
	case "target_gen_dir":
		return resolve.NewOriginlessStringValue("//out/Default/gen"), nil
	case "target_out_dir":
		return resolve.NewOriginlessStringValue("//out/Default/obj"), nil
	case "label_no_toolchain":
		return resolve.NewOriginlessStringValue("//stub:stub"), nil
	default:
		return resolve.NewOriginlessStringValue("stub"), nil
	}
}

type printFunction struct{}

func (printFunction) HelpShort() string { return "print: Stub." }
func (printFunction) Help() string      { return "Stub for print." }
func (printFunction) IsTarget() bool    { return false }
func (printFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return nil, nil
}

type notNeededFunction struct{}

func (notNeededFunction) HelpShort() string { return "not_needed: Stub." }
func (notNeededFunction) Help() string      { return "Stub for not_needed." }
func (notNeededFunction) IsTarget() bool    { return false }
func (notNeededFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	scope.MarkAllUsed()
	for _, arg := range args {
		if scopeArg, ok := arg.(*resolve.ScopeValue); ok {
			scopeArg.Scope().MarkAllUsed()
		}
	}
	return nil, nil
}

type splitListFunction struct{}

func (splitListFunction) HelpShort() string { return "split_list: Stub." }
func (splitListFunction) Help() string      { return "Stub for split_list." }
func (splitListFunction) IsTarget() bool    { return false }
func (splitListFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return &resolve.ListValue{}, nil
}

type filterExcludeFunction struct{}

func (filterExcludeFunction) HelpShort() string { return "filter_exclude: Stub." }
func (filterExcludeFunction) Help() string      { return "Stub for filter_exclude." }
func (filterExcludeFunction) IsTarget() bool    { return false }
func (filterExcludeFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return &resolve.ListValue{}, nil
}

type stringJoinFunction struct{}

func (stringJoinFunction) HelpShort() string { return "string_join: Stub." }
func (stringJoinFunction) Help() string      { return "Stub for string_join." }
func (stringJoinFunction) IsTarget() bool    { return false }
func (stringJoinFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return &resolve.StringValue{}, nil
}





type templateFunction struct{}

func (templateFunction) HelpShort() string { return "template: Define a template rule." }
func (templateFunction) Help() string      { return "template: Define a template rule." }
func (templateFunction) IsTarget() bool    { return false }
func (templateFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("Need exactly one string arg to template.")
	}
	templateNameValue, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, err
	}
	templateName := templateNameValue.RawGNString()

	if existing := scope.GetTemplate(templateName); existing != nil {
		return nil, fmt.Errorf("Duplicate template definition for %s.", templateName)
	}

	// The template captures a closure of the current scope.
	closure := scope.MakeClosure()
	t := resolve.NewTemplate(closure, call)
	scope.AddTemplate(templateName, t)

	// All values in scope before this template definition are exempted from unused variable checking
	// to avoid spurious unused warnings from things referenced inside the template.
	scope.MarkAllUsed()

	return nil, nil
}

type forwardVariablesFromFunction struct{}

func (forwardVariablesFromFunction) HelpShort() string {
	return "forward_variables_from: copies variables from a scope."
}
func (forwardVariablesFromFunction) Help() string   { return "Stub for forward_variables_from." }
func (forwardVariablesFromFunction) IsTarget() bool { return false }
func (forwardVariablesFromFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) < 2 || len(args) > 3 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for forward_variables_from.",
		}
	}

	fromScopeVal, ok := args[0].(*resolve.ScopeValue)
	if !ok {
		return nil, resolve.TypeError{Value: args[0], Msg: "forward_variables_from: First argument must be a scope."}
	}
	fromScope := fromScopeVal.Scope()
	fromScope.MarkAllUsed() // Prevent unused variable warnings on the invoker

	// 2nd arg: what to copy
	var isStar bool
	var toCopy []string
	if starStr, ok := args[1].(*resolve.StringValue); ok {
		if starStr.RawGNString() != "*" {
			return nil, resolve.TypeError{Value: args[1], Msg: "Expected '*' or a list of strings."}
		}
		isStar = true
	} else if listVal, ok := args[1].(*resolve.ListValue); ok {
		for _, item := range listVal.Elements() {
			if s, ok := item.(*resolve.StringValue); ok {
				toCopy = append(toCopy, s.RawGNString())
			} else {
				return nil, resolve.TypeError{Value: item, Msg: "Variable names to forward must be strings."}
			}
		}
	} else {
		return nil, resolve.TypeError{Value: args[1], Msg: "Expected '*' or a list of strings."}
	}

	// 3rd arg: exclusions
	exclusions := make(map[string]bool)
	if len(args) == 3 {
		if !isStar {
			return nil, resolve.TypeError{Value: args[2], Msg: "Exclusion list can only be provided when forwarding '*'."}
		}
		listVal, ok := args[2].(*resolve.ListValue)
		if !ok {
			return nil, resolve.TypeError{Value: args[2], Msg: "Exclusions must be a list of strings."}
		}
		for _, item := range listVal.Elements() {
			if s, ok := item.(*resolve.StringValue); ok {
				exclusions[s.RawGNString()] = true
			} else {
				return nil, resolve.TypeError{Value: item, Msg: "Variable names in exclusion list must be strings."}
			}
		}
	}

	if isStar {
		// Just copy everything manually honoring exclusions and private vars.
		// Scope.NonRecursiveMergeTo does this but harder to exclude specific vars.
		for ident, val := range fromScope.ValuesInCurrentScope() {
			if exclusions[ident] {
				continue // Excluded
			}
			if strings.HasPrefix(ident, "_") {
				continue // Skip private
			}
			scope.SetValue(ident, val, call)
		}
		for ident, templ := range fromScope.TemplatesInCurrentScope() {
			if exclusions[ident] {
				continue
			}
			if strings.HasPrefix(ident, "_") {
				continue
			}
			scope.AddTemplate(ident, templ)
		}
	} else {
		// Copy explicit list
		for _, ident := range toCopy {
			if val := fromScope.ValueInCurrentScope(ident); val != nil {
				scope.SetValue(ident, val, call)
			}
			if templ := fromScope.TemplateInCurrentScope(ident); templ != nil {
				scope.AddTemplate(ident, templ)
			}
		}
	}

	return nil, nil
}
