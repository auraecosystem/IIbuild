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
	"action":                targetFunction{schema: &schemas.ActionSchema},
	"action_foreach":        targetFunction{schema: &schemas.ActionForeachSchema},
	"bundle_data":           targetFunction{schema: &schemas.BundleDataSchema},
	"generated_file":        targetFunction{schema: &schemas.GeneratedFileSchema},
	"create_bundle":         targetFunction{schema: &schemas.CreateBundleSchema},
	"assert":                   resolve.AssertFunction{},

	"get_target_outputs":       getTargetOutputsFunction{},
	"get_path_info":            getPathInfoFunction{},
	"get_label_info":           getLabelInfoFunction{},
	"getenv":                   getenvFunction{},

	"forward_variables_from":   forwardVariablesFromFunction{},
	"process_file_template":    processFileTemplateFunction{},

	"string_hash":              stringHashFunction{},
	"path_exists":              pathExistsFunction{},
	"print":                  printFunction{},
	"read_file":             readFileFunction{},
	"config":                configFunction{},
	"declare_args":          declareArgsFunction{},
	"defined":               resolve.DefinedFunction{},
	"exec_script":           execScriptFunction{},
	"foreach":               resolve.ForeachFunction{},
	"copy":                  targetFunction{schema: &schemas.CopySchema},
	"executable":            targetFunction{schema: &schemas.ExecutableSchema},
	"filter_exclude":        filterExcludeFunction{},
	"filter_include":        filterIncludeFunction{},
	"filter_labels_exclude": filterLabelsExcludeFunction{},
	"filter_labels_include": filterLabelsIncludeFunction{},
	"group":                 targetFunction{schema: &schemas.GroupSchema},
	"import":                importFunction{},
	"len":                   lenFunction{},
	"loadable_module":       targetFunction{schema: &schemas.LoadableModuleSchema},
	"rebase_path":           rebasePathFunction{},
	"rust_library":          targetFunction{schema: &schemas.RustLibrarySchema},
	"rust_proc_macro":       targetFunction{schema: &schemas.RustProcMacroSchema},
	"not_needed":            notNeededFunction{},
	"notneeded":             notNeededFunction{},
	"set_default_toolchain": setDefaultToolchainFunction{},
	"string_join":           stringJoinFunction{},
	"write_file":            writeFileFunction{},
	"set_defaults":          setDefaultsFunction{},
	"template":              templateFunction{},
	"shared_library":        targetFunction{schema: &schemas.SharedLibrarySchema},
	"source_set":            targetFunction{schema: &schemas.SourceSetSchema},
	"split_list":            splitListFunction{},
	"static_library":        targetFunction{schema: &schemas.StaticLibrarySchema},
	"string_replace":        stringReplaceFunction{},
	"string_split":          stringSplitFunction{},
	"target":                targetBuiltinFunction{},
	"toolchain":             toolchainFunction{},
	"tool":                  graph.ToolFunction{},
}
