// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"

	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type targetFunction struct {
	schema *graph.Schema
}

func (targetFunction) IsTarget() bool { return true }
func (f targetFunction) HelpShort() string {
	return fmt.Sprintf("%s: %s", f.schema.Name, f.schema.Summary)
}
func (f targetFunction) Help() string { return f.HelpShort() } // TODO: support full description
func (f targetFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}
	if ctx.isProcessingBuildConfig() {
		return nil, ItemInBuildConfigError{OriginFunction: resolve.OriginFunction{Call: call}}
	}

	if len(args) == 0 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Target name is missing.",
		}
	}
	nameValue, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, err
	}

	target, err := f.schema.Generate(ctx.sourceDir, scope, ctx.settings.toolchainLabel, call, nameValue, block)
	if nameValue.RawGNString() == "base" {
		fmt.Printf("!!! GENERATED BASE: error=%v mode=%s\n", err, f.schema.Name)
	}
	if err != nil {
		return nil, err
	}
	if ctx.itemCollector != nil {
		ctx.itemCollector.Add(target)
	}
	return nil, nil
}

type toolchainFunction struct{}

func (toolchainFunction) IsTarget() bool    { return false }
func (toolchainFunction) HelpShort() string { return "toolchain: Defines a toolchain." }
func (toolchainFunction) Help() string      { return "" }
func (f toolchainFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}
	if ctx.isProcessingBuildConfig() {
		return nil, ItemInBuildConfigError{OriginFunction: resolve.OriginFunction{Call: call}}
	}

	if len(args) == 0 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Incorrect arguments.",
			Help:           "This function requires a single string argument.",
		}
	}
	nameValue, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, err
	}

	toolchain, err := graph.NewToolchain(ctx.sourceDir, scope, call, nameValue, block)
	if err != nil {
		return nil, err
	}

	if ctx.itemCollector != nil {
		ctx.itemCollector.Add(toolchain)
	}
	return nil, nil
}

type targetBuiltinFunction struct{}

func (targetBuiltinFunction) IsTarget() bool    { return true }
func (targetBuiltinFunction) HelpShort() string { return "target: Declare a target with the given type." }
func (targetBuiltinFunction) Help() string      { return "target: Declare a target with the given type." }

func (f targetBuiltinFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for target().",
			Help:           "target() takes exactly two arguments: the target type and the target name.",
		}
	}

	targetTypeVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "First argument to target() must be a string (the target type)."}
	}
	targetTypeName := targetTypeVal.RawGNString()

	// 1. In C++ GN, `target()` uses a template if one with that name exists, UNLESS
	// we are currently executing inside a template of the exact same name.
	// This exception prevents infinite recursion when overriding built-in targets.
	t := scope.GetTemplate(targetTypeName)
	if targetTypeName == "component" {
		fmt.Printf("target() called with %q, found template? %v, executingTemplate=%q\n", targetTypeName, t != nil, scope.GetExecutingTemplateName())
	}
	if t != nil && scope.GetExecutingTemplateName() != targetTypeName {
		if block == nil {
			return nil, resolve.TypeError{
				Msg: "This template invocation requires a block.",
			}
		}
		templateArgs := []resolve.Value{args[1]}
		return t.Invoke(scope, call, targetTypeName, templateArgs, block)
	}

	// 2. Try builtin functions if no template matched or we are inside a template matching the name
	info, ok := FunctionMap[targetTypeName]
	if ok && info.IsTarget() {
		if subFunc, isBlock := info.(resolve.BlockFunctionInfo); isBlock {
			// Forward only the second argument (the name) to the underlying target function
			return subFunc.Run(scope, call, []resolve.Value{args[1]}, block)
		}
		return nil, fmt.Errorf("target() type %q is not a block function", targetTypeName)
	}

	return nil, resolve.TypeError{
		Msg: fmt.Sprintf("Unknown target type: %q", targetTypeName),
	}
}
