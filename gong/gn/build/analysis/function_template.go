// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

// templateFunction implements the 'template' built-in function.
type templateFunction struct{}

func (templateFunction) HelpShort() string { return "template: Define a template rule." }
func (templateFunction) Help() string      { return "template: Define a template rule." }
func (templateFunction) IsTarget() bool    { return false }

func (templateFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("template requires exactly one argument (the name)")
	}
	nameValue, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, err
	}
	templateName := nameValue.RawGNString()

	// Capture the current scope as a closure.
	scope.AddFunction(templateName, &templateInstance{closure: scope, definition: call})

	return nil, nil
}

// templateInstance represents a defined template. It implements resolve.BlockFunctionInfo
// so it can be called like a function.
type templateInstance struct {
	closure    *resolve.Scope
	definition *parse.FunctionCallNode
}

func (t *templateInstance) HelpShort() string { return "Template rule" }
func (t *templateInstance) Help() string      { return "A template rule defined in the build file." }
func (t *templateInstance) IsTarget() bool    { return false }

func (t *templateInstance) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("template invocation requires at least one argument (target_name)")
	}
	targetName := args[0]

	// 1. Run the invocation block to evaluate variables.
	invocationScope := scope.NewNestedScope()
	// Set target_name in invocation scope.
	invocationScope.SetValue("target_name", targetName, call)

	if _, err := resolve.ExecuteNode(block, invocationScope); err != nil {
		return nil, err
	}

	// 2. Set up the scope to run the template rule.
	// We use the captured closure as the parent of the templateScope.
	templateScope := t.closure.NewNestedScope()

	// Override itemCollector and sourceDir from the invocation scope context.
	if ctx, ok := templateScope.ExecContext().(*scopeContext); ok {
		if invocationCtx, ok := scope.ExecContext().(*scopeContext); ok {
			ctx.itemCollector = invocationCtx.itemCollector
			ctx.sourceDir = invocationCtx.sourceDir
		}
	}

	// 3. Set 'invoker' and 'target_name' in the template scope.
	invokerValue := resolve.NewScopeValue(invocationScope)
	templateScope.SetValue("invoker", invokerValue, call)
	templateScope.SetValue("target_name", targetName, call)

	// 4. Run the template definition block.
	if _, err := resolve.ExecuteNode(t.definition.Block, templateScope); err != nil {
		return nil, err
	}

	// Mark magical variables as used to prevent unused variable warnings if they are not read.
	invocationScope.Value("target_name", true)
	templateScope.Value("invoker", true)
	templateScope.Value("target_name", true)

	// 5. Check for unused variables in the invocation scope (invoker).
	if err := invocationScope.CheckForUnusedVars(); err != nil {
		return nil, err
	}

	// Check unused vars in template scope.
	if err := templateScope.CheckForUnusedVars(); err != nil {
		return nil, err
	}

	return nil, nil
}
