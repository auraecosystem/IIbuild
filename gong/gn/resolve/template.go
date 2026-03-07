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
	SetTargetDefaults(string, *Scope)
	TargetDefaultsMap() map[string]*Scope
}

// Invoke executes the template using the provided arguments and block.
func (t *Template) Invoke(scope *Scope, invocation *parse.FunctionCallNode, templateName string, args []Value, block *parse.BlockNode) (Value, error) {
	invocationScope := scope.NewNestedScope()
	if provider, ok := scope.ExecContext().(TargetDefaultsProvider); ok {
		if defaults := provider.GetTargetDefaults(templateName); defaults != nil {
			fmt.Printf("DEBUG: Found defaults for template %q\n", templateName)
			defaults.NonRecursiveMergeTo(invocationScope, ScopeMergeOptions{
				DestinationClobber: true,
			})
			fmt.Printf("DEBUG: After merge, invocationScope has configs: %v\n", invocationScope.Value("configs", true) != nil)
		} else {
			fmt.Printf("DEBUG: Defaults NOT found for template %q\n", templateName)
		}
	} else {
		fmt.Printf("DEBUG: scope.ExecContext() is NOT TargetDefaultsProvider\n")
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("template invocation requires at least one argument")
	}
	targetNameValue := args[0]
	invocationScope.SetValue("target_name", targetNameValue.CopyWithOrigin(invocation), invocation)

	if _, err := ExecuteNode(block, invocationScope); err != nil {
		return nil, err
	}

	templateScope := &Scope{
		parent:                t.closure,
		execContext:           scope.execContext,
		programmaticProvider:  scope.programmaticProvider,
		templates:             make(map[string]*Template),
		values:                make(map[string]record),
		executingTemplateName: templateName,
	}

	invokerValue := &ScopeValue{
		origin: invocation,
		scope:  invocationScope,
	}
	templateScope.SetValue("invoker", invokerValue, invocation)

	targetNameValue = targetNameValue.CopyWithOrigin(invocation)
	templateScope.SetValue("target_name", targetNameValue, invocation)

	result, err := ExecuteNode(t.definition.Block, templateScope)
	if err != nil {
		return nil, err
	}

	if err := invocationScope.CheckForUnusedVars(); err != nil {
		return nil, err
	}

	if err := templateScope.CheckForUnusedVars(); err != nil {
		return nil, err
	}

	return result, nil
}
