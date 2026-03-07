// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type filterLabelsIncludeFunction struct{}

func (filterLabelsIncludeFunction) HelpShort() string { return "filter_labels_include: Stub." }
func (filterLabelsIncludeFunction) Help() string      { return "Stub for filter_labels_include." }
func (filterLabelsIncludeFunction) IsTarget() bool    { return false }
func (filterLabelsIncludeFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return &resolve.ListValue{}, nil
}

type filterLabelsExcludeFunction struct{}

func (filterLabelsExcludeFunction) HelpShort() string { return "filter_labels_exclude: Stub." }
func (filterLabelsExcludeFunction) Help() string      { return "Stub for filter_labels_exclude." }
func (filterLabelsExcludeFunction) IsTarget() bool    { return false }
func (filterLabelsExcludeFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return &resolve.ListValue{}, nil
}
