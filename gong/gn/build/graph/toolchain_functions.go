// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import (
	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type toolExecContext struct {
	baseContext resolve.ExecContext
	toolchain   *Toolchain
}

func (t toolExecContext) BaseConfig() *resolve.Scope {
	return t.baseContext.BaseConfig()
}
func (t toolExecContext) NestedContext() resolve.ExecContext {
	return toolExecContext{
		baseContext: t,
		toolchain:   t.toolchain,
	}
}

// NewToolchain creates a new toolchain from a toolchain definition.
// It executes the toolchain's block in a nested scope and collects the tools defined in it.
func NewToolchain(dir fs.SourceDir, scope *resolve.Scope, call *parse.FunctionCallNode, nameValue *resolve.StringValue, block *parse.BlockNode) (*Toolchain, error) {
	name := nameValue.RawGNString()
	label := environment.Label{Dir: dir, Name: name}

	// Create the new toolchain object
	// TODO: buildDependencyFiles needs to be collected from the scope.
	toolchain := &Toolchain{
		ItemInfo: ItemInfo{
			label: label,
		},
		Tools: make(map[string]*Tool),
	}
	toolchain.definedFrom = call

	// Scope for executing the toolchain's block.
	blockScope := scope.NewNestedScopeWithContext(toolExecContext{
		baseContext: scope.ExecContext().NestedContext(),
		toolchain:   toolchain,
	})
	if _, err := resolve.ExecuteNode(block, blockScope); err != nil {
		return nil, err
	}

	err := blockScope.CheckForUnusedVars()
	if err != nil {
		return nil, err
	}
	return toolchain, nil
}

type ToolFunction struct{}

func (ToolFunction) HelpShort() string { return "tool: Specify arguments to a toolchain tool." }
func (ToolFunction) Help() string      { return "" }
func (ToolFunction) IsTarget() bool    { return false }

func (ToolFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	// Find the toolchain definition we're executing inside of.
	toolchainContext, ok := scope.ExecContext().(toolExecContext)
	if !ok {
		return nil, ToolOutsideToolchain{}
	}
	toolchain := toolchainContext.toolchain

	if len(args) != 1 {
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
	name := nameValue.RawGNString()

	blockScope := scope.NewNestedScopeWithContext(scope.ExecContext().NestedContext())
	if _, err := resolve.ExecuteNode(block, blockScope); err != nil {
		return nil, err
	}

	// TODO: verify tool name is valid for this toolchain.
	tool := NewTool(name)
	tool.definedFrom = call

	// Command required unless 'action' tool.
	v := blockScope.Value("command", true)
	wantCommand := name != "action"
	gotCommand := v != nil
	if gotCommand != wantCommand {
		err := ToolError{
			OriginNode: parse.OriginNode{Node: tool.definedFrom},
			message:    "This tool's command is bad.",
		}
		if !wantCommand {
			err.helpText = `This tool doesn't support "command".`
		} else {
			err.helpText = `This tool requires "command" to be defined.`
		}
		return nil, err
	}
	if gotCommand {
		sv, err := resolve.AsValue[*resolve.StringValue](v)
		if err != nil {
			return nil, err
		}
		// TODO: need to parse the substitution pattern here.
		tool.Command = sv.RawGNString()
	}

	// Outputs.
	// For now, just assume simple list.
	if v := blockScope.Value("outputs", true); v != nil {
		lv, err := resolve.AsValue[*resolve.ListValue](v)
		if err != nil {
			return nil, err
		}
		for item := range lv.Values() {
			sv, err := resolve.AsValue[*resolve.StringValue](item)
			if err != nil {
				return nil, err
			}
			tool.outputs = append(tool.outputs, sv.RawGNString())
		}
	}

	// Description (optional).
	if v := blockScope.Value("description", true); v != nil {
		sv, err := resolve.AsValue[*resolve.StringValue](v)
		if err != nil {
			return nil, err
		}
		tool.Description = sv.RawGNString()
	}

	// Values that haven't been implemented yet.
	// TODO: Use these values.
	blockScope.Value("default_output_dir", true)
	blockScope.Value("default_output_extension", true)
	blockScope.Value("depend_output", true)
	blockScope.Value("depsformat", true)
	blockScope.Value("link_output", true)
	blockScope.Value("output_prefix", true)
	blockScope.Value("rspfile_content", true)

	toolchain.Tools[name] = tool
	return nil, blockScope.CheckForUnusedVars()
}
