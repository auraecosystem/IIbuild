// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/build/graph/schemas"
	"go.chromium.org/build/gong/gn/resolve"
)

// FunctionMap returns a map of GN buildfile functions to their implementations.
// It requires the top-level BuildSettings object.
func FunctionMap(buildSettings *environment.BuildSettings) map[string]resolve.FunctionInfo {
	return map[string]resolve.FunctionInfo{
		"action":                targetFunction{schema: &schemas.ActionSchema},
		"action_foreach":        targetFunction{schema: &schemas.ActionForeachSchema},
		"assert":                resolve.AssertFunction{},
		"bundle_data":           targetFunction{schema: &schemas.BundleDataSchema},
		"component":             targetFunction{schema: &schemas.ComponentSchema},
		"config":                configFunction{},
		"copy":                  targetFunction{schema: &schemas.CopySchema},
		"create_bundle":         targetFunction{schema: &schemas.CreateBundleSchema},
		"declare_args":          declareArgsFunction{},
		"defined":               resolve.DefinedFunction{},
		"exec_script":           execScriptFunction{},
		"executable":            targetFunction{schema: &schemas.ExecutableSchema},
		"filter_exclude":        filterExcludeFunction{},
		"filter_include":        filterIncludeFunction{},
		"foreach":               resolve.ForeachFunction{},
		"forward_variables_from": forwardVariablesFromFunction{},
		"generated_file":        targetFunction{schema: &schemas.GeneratedFileSchema},
		"getenv":                getenvFunction{},
		"get_label_info":        getLabelInfoFunction{},
		"get_path_info":         getPathInfoFunction{},
		"group":                 targetFunction{schema: &schemas.GroupSchema},
		"import":                importFunction{},
		"not_needed":            notNeededFunction{},
		"path_exists":           pathExistsFunction{},
		"print":                 printFunction{},
		"process_file_template": processFileTemplateFunction{},
		"read_file":             readFileFunction{},
		"rebase_path":           rebasePathFunction{},
		"rust_library":          targetFunction{schema: &schemas.RustLibrarySchema},
		"set_defaults":          &setDefaultsFunction{},
		"set_default_toolchain": setDefaultToolchainFunction{},
		"shared_library":        targetFunction{schema: &schemas.SharedLibrarySchema},
		"source_set":            targetFunction{schema: &schemas.SourceSetSchema},
		"split_list":            splitListFunction{},
		"static_library":        targetFunction{schema: &schemas.StaticLibrarySchema},
		"string_join":           stringJoinFunction{},
		"string_replace":        stringReplaceFunction{},
		"string_split":          stringSplitFunction{},
		"template":              templateFunction{},
		"toolchain":             toolchainFunction{},
		"tool":                  graph.ToolFunction{},
		"target":                targetBuiltinFunction{},
		"write_file":            writeFileFunction{},
	}
}
