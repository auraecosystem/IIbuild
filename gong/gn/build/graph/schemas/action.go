// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package schemas

import (
	"maps"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
)

var ActionSchema = graph.Schema{
	Name:    "action",
	Summary: "Declare a target that runs a script a single time.",
	Vars: map[string]graph.TargetVar{
		"script":                 graph.FileVar{},
		"inputs":                 graph.FileListVar{},
		"sources":                graph.FileListVar{},
		"outputs":                graph.FileListVar{},
		"args":                   graph.StringListVar{},
		"response_file_contents": graph.StringListVar{},
		"depfile":                graph.StringVar{},
		"deps":                   graph.LabelListVar{Expected: &graph.Target{}},
		"data_deps":              graph.LabelListVar{Expected: &graph.Target{}},
		"public_deps":            graph.LabelListVar{Expected: &graph.Target{}},
		"testonly":               graph.BoolVar{},
	},
	IgnoreUnusedVars: true,
	Resolver: func(ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
		script, err := ctx.SourceFileFor("script")
		if err != nil {
			return nil, ActionMissingScriptError{}
		}

		// TODO: if response_file_contents is set but args doesn't use {{response_file_name}}
		// or the other way around, we should throw an error:
		// https://source.chromium.org/gn/gn/+/main:src/gn/action_target_generator.cc;l=94-109;drc=ad1e5ce10f06ef9a1a1d91b2e48231d6b3eecbe2
		var args []string
		for arg, err := range ctx.StringsFor("args") {
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
		}

		var inputs []fs.SourceFile
		for f, err := range ctx.SourceFilesFor("inputs") {
			if err != nil {
				// TODO: fix SourceFilesFor to distinguish error because none and error from iter.
				break
			}
			inputs = append(inputs, f)
		}
		for f, err := range ctx.SourceFilesFor("sources") {
			if err != nil {
				// TODO: fix SourceFilesFor to distinguish error because none and error from iter.
				break
			}
			inputs = append(inputs, f)
		}

		var outputNames []string
		for f, err := range ctx.SourceFilesFor("outputs") {
			if err != nil {
				return nil, err
			}
			outputNames = append(outputNames, f.Filename())
		}

		depfile, _ := ctx.StringFor("depfile")

		var rspfileContent []string
		for str, err := range ctx.StringsFor("response_file_contents") {
			if err != nil {
				// TODO: fix SourceFilesFor to distinguish error because none and error from iter.
				break
			}
			rspfileContent = append(rspfileContent, str)
		}

		outputs, err := ctx.DeclareScript(script, args, outputNames, inputs, depfile, rspfileContent)
		if err != nil {
			return nil, err
		}

		return DefaultMetadata{OutputPaths: outputs}, nil
	},
}

var ActionForeachSchema = graph.Schema{
	Name:    "action_foreach",
	Summary: "Declare a target that runs a script over a set of files.",
	Vars: map[string]graph.TargetVar{
		"script":      graph.FileVar{},
		"sources":     graph.FileListVar{},
		"outputs":     graph.FileListVar{},
		"args":        graph.StringListVar{},
		"depfile":     graph.StringVar{},
		"deps":        graph.LabelListVar{Expected: &graph.Target{}},
		"data_deps":   graph.LabelListVar{Expected: &graph.Target{}},
		"public_deps": graph.LabelListVar{Expected: &graph.Target{}},
		"testonly":    graph.BoolVar{},
	},
	IgnoreUnusedVars: true,
	Resolver: func(ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
		script, err := ctx.SourceFileFor("script")
		if err != nil {
			return nil, ActionMissingScriptError{}
		}

		var args []string
		for arg, err := range ctx.StringsFor("args") {
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
		}

		var sources []fs.SourceFile
		for f, err := range ctx.SourceFilesFor("sources") {
			if err != nil {
				break
			}
			sources = append(sources, f)
		}

		var outputPatterns []string
		for f, err := range ctx.SourceFilesFor("outputs") {
			if err != nil {
				return nil, err
			}
			outputPatterns = append(outputPatterns, f.Filename())
		}

		depfile, _ := ctx.StringFor("depfile")

		outputs, err := ctx.DeclareScriptForeach(script, args, sources, outputPatterns, depfile)
		if err != nil {
			return nil, err
		}

		return DefaultMetadata{OutputPaths: outputs}, nil
	},
}

func init() {
	maps.Copy(ActionSchema.Vars, graph.ConfigVars)
	maps.Copy(ActionForeachSchema.Vars, graph.ConfigVars)
}
