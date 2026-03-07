// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"strings"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type forwardVariablesFromFunction struct{}

func (forwardVariablesFromFunction) HelpShort() string {
	return "forward_variables_from: Copies variables from a scope."
}

func (forwardVariablesFromFunction) Help() string {
	return "Stub for forward_variables_from."
}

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

	var isStar bool
	var toCopy []string
	if starStr, ok := args[1].(*resolve.StringValue); ok {
		if starStr.RawGNString() != "*" {
			return nil, resolve.TypeError{Value: args[1], Msg: "Expected '*' or a list of strings."}
		}
		isStar = true
	} else if listVal, ok := args[1].(*resolve.ListValue); ok {
		// In gong, we use v.Values() to iterate over ListValue
		for item := range listVal.Values() {
			if s, ok := item.(*resolve.StringValue); ok {
				toCopy = append(toCopy, s.RawGNString())
			} else {
				return nil, resolve.TypeError{Value: item, Msg: "Variable names to forward must be strings."}
			}
		}
	} else {
		return nil, resolve.TypeError{Value: args[1], Msg: "Expected '*' or a list of strings."}
	}

	exclusions := make(map[string]bool)
	if len(args) == 3 {
		listVal, ok := args[2].(*resolve.ListValue)
		if !ok {
			return nil, resolve.TypeError{Value: args[2], Msg: "Exclusions must be a list of strings."}
		}
		for item := range listVal.Values() {
			if s, ok := item.(*resolve.StringValue); ok {
				exclusions[s.RawGNString()] = true
			} else {
				return nil, resolve.TypeError{Value: item, Msg: "Variable names in exclusion list must be strings."}
			}
		}
	}

	if isStar {
		// Use fromScopeVal.Values() in gong
		for ident, val := range fromScopeVal.Values() {
			if exclusions[ident] {
				continue
			}
			if strings.HasPrefix(ident, "_") {
				continue // Skip private
			}
			// GN excludes these from "*" forwarding.
			if ident == "target_name" || ident == "invoker" || ident == "template_name" {
				continue
			}
			fromScope.Value(ident, true) // Mark as used in the source scope!
			scope.SetValue(ident, val, call)
			scope.MarkUsed(ident) // Mark as used in the destination scope!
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
		for _, ident := range toCopy {
			if exclusions[ident] {
				continue
			}
			if val := fromScope.Value(ident, true); val != nil {
				scope.SetValue(ident, val, call)
			}
			if templ := fromScope.GetTemplate(ident); templ != nil {
				scope.AddTemplate(ident, templ)
			}
		}
	}

	return nil, nil
}
