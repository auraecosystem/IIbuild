// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type getTargetOutputsFunction struct{}

func (getTargetOutputsFunction) HelpShort() string {
	return "get_target_outputs: [file list] Get the list of outputs from a target."
}
func (getTargetOutputsFunction) Help() string {
	return "get_target_outputs: [file list] Get the list of outputs from a target."
}
func (getTargetOutputsFunction) IsTarget() bool { return false }
func (getTargetOutputsFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 1 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Expected one argument.",
		}
	}

	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	label, err := environment.ResolveLabel(ctx.sourceDir, ctx.settings.toolchainLabel, args[0])
	if err != nil {
		return nil, err
	}

	if ctx.itemCollector == nil {
		return nil, fmt.Errorf("no targets defined in this context")
	}

	var foundTarget *graph.Target
	for _, item := range ctx.itemCollector.Items {
		if item.Label() == label {
			if t, ok := item.(*graph.Target); ok {
				foundTarget = t
			} else {
				return nil, resolve.TypeError{
					Value: args[0],
					Msg:   fmt.Sprintf("Label does not refer to a target. %s refers to a %T.", label.UserVisibleString(false), item),
				}
			}
			break
		}
	}

	if foundTarget == nil {
		return nil, fmt.Errorf("Target not found in this context.\n%s\nwas not found. get_target_outputs() can only be used for targets\npreviously defined in the current file.", label.UserVisibleString(false))
	}

	var outputVals []resolve.Value
	var outputPatterns []string
	if v, ok := foundTarget.Values["outputs"]; ok {
		switch v.(type) {
		case graph.StringListValue:
			for s, err := range foundTarget.StringsFor("outputs") {
				if err != nil {
					return nil, err
				}
				outputPatterns = append(outputPatterns, s)
			}
		case graph.FileListValue:
			for file, err := range foundTarget.SourceFilesFor("outputs") {
				if err != nil {
					return nil, err
				}
				outputPatterns = append(outputPatterns, file.Filename())
			}
		default:
			return nil, fmt.Errorf("unexpected type for outputs: %T", v)
		}
	}

	needsExpansion := foundTarget.Schema.Name == "action_foreach" || foundTarget.Schema.Name == "copy" || foundTarget.Schema.Name == "bundle_data"
	if needsExpansion {
		var sources []fs.SourceFile
		for src, err := range foundTarget.SourceFilesFor("sources") {
			if err != nil {
				// No sources, break out.
				break
			}
			sources = append(sources, src)
		}
		outDir := foundTarget.OutDir(ctx.settings.buildSettings, ctx.settings.buildSettings.DefaultToolchain)
		for _, src := range sources {
			for _, exp := range foundTarget.ExpandOutputPatterns(outputPatterns, src, outDir) {
				if sf, err := exp.AsSourceFile(); err == nil {
					outputVals = append(outputVals, resolve.NewOriginlessStringValue(sf.Filename()))
				} else {
					return nil, err
				}
			}
		}
	} else {
		for _, p := range outputPatterns {
			outputVals = append(outputVals, resolve.NewOriginlessStringValue(p))
		}
	}

	return resolve.NewOriginlessListValue(outputVals), nil
}
