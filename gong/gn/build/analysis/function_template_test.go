// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"
	"testing"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type mockTargetFunction struct{}

func (mockTargetFunction) HelpShort() string { return "" }
func (mockTargetFunction) Help() string      { return "" }
func (mockTargetFunction) IsTarget() bool    { return true }
func (mockTargetFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value, block *parse.BlockNode) (resolve.Value, error) {
	if block != nil {
		blockScope := scope.NewNestedScope()
		_, err := resolve.ExecuteNode(block, blockScope)
		if err != nil {
			return nil, err
		}
		if val := blockScope.Value("mock_magic_value", true); val != nil {
			if boolVal, ok := val.(*resolve.BooleanValue); ok && boolVal.Value() {
				return nil, nil // Great!
			}
		}
		return nil, fmt.Errorf("mock_magic_value was not true")
	}
	return nil, nil
}


func TestTemplate(t *testing.T) {
	root := parseGniTest(t, "testdata/template.gni")

	_, err := resolve.ExecuteNode(root, resolve.NewScope(nil, map[string]resolve.FunctionInfo{
		"assert":         resolve.AssertFunction{},
		"assert_failure": resolve.AssertFailureFunction{},
		"template":       templateFunction{},
		"mock_target":    mockTargetFunction{},
	}))
	if err != nil {
		t.Errorf("execute failed: %v", err)
	}
}
