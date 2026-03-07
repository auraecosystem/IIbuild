// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/build/graph/schemas"
	"go.chromium.org/build/gong/gn/resolve"
)

// FunctionMap maps GN buildfile functions to their implementations.
var FunctionMap = map[string]resolve.FunctionInfo{
	"action":                 targetFunction{schema: &schemas.ActionSchema},
	"action_foreach":         targetFunction{schema: &schemas.ActionForeachSchema},
	"assert":                 resolve.AssertFunction{},
	"bundle_data":            targetFunction{schema: &schemas.BundleDataSchema},
	"config":                 configFunction{},
	"copy":                   targetFunction{schema: &schemas.CopySchema},
	"create_bundle":          targetFunction{schema: &schemas.CreateBundleSchema},
	"declare_args":           declareArgsFunction{},
	"defined":                resolve.DefinedFunction{},
	"exec_script":            execScriptFunction{},
	"executable":             targetFunction{schema: &schemas.ExecutableSchema},
	"filter_exclude":         filterExcludeFunction{},
	"filter_include":         filterIncludeFunction{},
	"filter_labels_exclude":  filterLabelsExcludeFunction{},
	"filter_labels_include":  filterLabelsIncludeFunction{},
	"foreach":                resolve.ForeachFunction{},
	"forward_variables_from": forwardVariablesFromFunction{},
	"generated_file":         targetFunction{schema: &schemas.GeneratedFileSchema},
	"get_label_info":         getLabelInfoFunction{},
	"get_path_info":          getPathInfoFunction{},
	"get_target_outputs":     getTargetOutputsFunction{},
	"getenv":                 getenvFunction{},
	"group":                  targetFunction{schema: &schemas.GroupSchema},
	"import":                 importFunction{},
	"len":                    lenFunction{},
	"loadable_module":        targetFunction{schema: &schemas.LoadableModuleSchema},
	"not_needed":             notNeededFunction{},
	"notneeded":              notNeededFunction{},
	"path_exists":            pathExistsFunction{},
	"print":                  printFunction{},
	"process_file_template":  processFileTemplateFunction{},
	"read_file":              readFileFunction{},
	"rebase_path":            rebasePathFunction{},
	"rust_library":           targetFunction{schema: &schemas.RustLibrarySchema},
	"rust_proc_macro":        targetFunction{schema: &schemas.RustProcMacroSchema},
	"set_default_toolchain":  setDefaultToolchainFunction{},
	"set_defaults":           setDefaultsFunction{},
	"shared_library":         targetFunction{schema: &schemas.SharedLibrarySchema},
	"source_set":             targetFunction{schema: &schemas.SourceSetSchema},
	"split_list":             splitListFunction{},
	"static_library":         targetFunction{schema: &schemas.StaticLibrarySchema},
	"string_hash":            stringHashFunction{},
	"string_join":            stringJoinFunction{},
	"string_replace":         stringReplaceFunction{},
	"string_split":           stringSplitFunction{},
	"target":                 targetBuiltinFunction{},
	"template":               templateFunction{},
	"tool":                   graph.ToolFunction{},
	"toolchain":              toolchainFunction{},
	"write_file":             writeFileFunction{},
}

