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

func GenerateConfig(dir fs.SourceDir, scope *resolve.Scope, call *parse.FunctionCallNode, nameValue *resolve.StringValue, block *parse.BlockNode) (*Config, error) {
	name := nameValue.RawGNString()
	label := environment.Label{Dir: dir, Name: name}

	blockScope := scope.NewNestedScope()
	if _, err := resolve.ExecuteNode(block, blockScope); err != nil {
		return nil, err
	}

	// TODO: stub impl, need to store the values (cflags, etc)
	cfg := &Config{
		ItemInfo: ItemInfo{
			label:       label,
			definedFrom: call,
		},
	}

	err := blockScope.CheckForUnusedVars()
	if err != nil {
		return nil, err
	}
	return cfg, nil
}
