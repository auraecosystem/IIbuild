// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

// templateFunction is a function that defines a template rule.
type templateFunction struct{}

func (templateFunction) HelpShort() string {
	return "template: Define a template rule."
}
func (templateFunction) Help() string {
	return `template: Define a template rule.

  template(<template_name>) {
    <template definition>
  }

  Defines a template rule with the given name. Scoping rules are the same as
  standard target declarations. The template block will be executed when the
  template is invoked.
`
}
func (templateFunction) IsTarget() bool { return false }
func (templateFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	if len(args) != 1 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Need exactly one string arg to template.",
		}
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

	return nil, nil
}
