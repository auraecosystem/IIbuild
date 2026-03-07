// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resolve

import (
	"fmt"

	"go.chromium.org/build/gong/gn/parse"
)

// Template represents a GN template definition.
type Template struct {
	closure    *Scope
	definition *parse.FunctionCallNode
}

// NewTemplate makes a new Template with the given closure scope.
func NewTemplate(closure *Scope, def *parse.FunctionCallNode) *Template {
	return &Template{
		closure:    closure,
		definition: def,
	}
}

type TargetDefaultsProvider interface {
	GetTargetDefaults(string) *Scope
}

// Invoke executes the template using the provided arguments and block.
func (t *Template) Invoke(scope *Scope, invocation *parse.FunctionCallNode, templateName string, args []Value, block *parse.BlockNode) (Value, error) {
	// fmt.Printf("DEBUG: Invoking template %q\n", templateName)
	// 1. Run the invocation's block.
	invocationScope := scope.NewNestedScope()
	// FillTargetBlockScope roughly corresponds to executing the block in C++ GN.
	if provider, ok := scope.ExecContext().(TargetDefaultsProvider); ok {
		if defaults := provider.GetTargetDefaults(templateName); defaults != nil {
			// fmt.Printf("DEBUG: Found defaults for template %q\n", templateName)
			defaults.NonRecursiveMergeTo(invocationScope, ScopeMergeOptions{
				DestinationClobber: true,
			})
			// fmt.Printf("DEBUG: After merge, invocationScope configs: %v\n", val != nil)
		} else {
			// fmt.Printf("DEBUG: TargetDefaults for %q is nil\n", templateName)
		}
	} else {
		// fmt.Printf("DEBUG: ExecContext is not TargetDefaultsProvider, type is %T\n", scope.ExecContext())
	}
	// For now, let's execute the block.
	if _, err := ExecuteNode(block, invocationScope); err != nil {
		return nil, err
	}

	// 2. Set up the scope to run the template.
	templateScope := &Scope{
		parent:      t.closure,
		execContext: scope.execContext,
		templates:   make(map[string]*Template),
		values:      make(map[string]record),
	}

	// 3. Set the variables `invoker` and `target_name`.
	// We wrap the invocationScope in a ScopeValue.
	invokerValue := &ScopeValue{
		origin: invocation,
		scope:  invocationScope,
	}
	templateScope.SetValue("invoker", invokerValue, invocation)

	// Args[0] is the target name.
	if len(args) == 0 {
		return nil, fmt.Errorf("template invocation requires at least one argument")
	}
	targetNameValue := args[0]
	// If it doesn't originate from invocation, update it:
	templateScope.SetValue("target_name", targetNameValue.CopyWithOrigin(invocation), invocation)

	// 4. Execute the template block.
	result, err := ExecuteNode(t.definition.Block, templateScope)
	if err != nil {
		// Log whence it was called (to match GN stack traces).
		// Currently returning directly.
		return nil, err
	}

	// 5. Check for unused variables in the invocation scope (`invoker`).
	if err := invocationScope.CheckForUnusedVars(); err != nil {
		return nil, err
	}

	// 6. Check for unused variables in the template block itself.
	if err := templateScope.CheckForUnusedVars(); err != nil {
		return nil, err
	}

	return result, nil
}
