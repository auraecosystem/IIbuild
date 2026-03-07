package schemas

import (
	"go.chromium.org/build/gong/gn/build/graph"
)

var CreateBundleSchema = graph.Schema{
	Name: "create_bundle",
	Vars: map[string]graph.TargetVar{
		"bundle_root_dir":       graph.StringVar{},
		"bundle_contents_dir":   graph.StringVar{},
		"bundle_resources_dir":  graph.StringVar{},
		"bundle_executable_dir": graph.StringVar{},
		"bundle_deps_filter":    graph.LabelListVar{},
		"product_type":          graph.StringVar{},
		"code_signing_args":     graph.StringListVar{},
		"code_signing_script":   graph.FileVar{},
		"code_signing_sources":  graph.FileListVar{},
		"code_signing_outputs":  graph.FileListVar{},
		"xcode_test_application_name":     graph.StringVar{},
		"partial_info_plist":              graph.FileVar{},
		"xcassets_compiler_flags":         graph.StringListVar{},
		"transparent":           graph.BoolVar{},
	},
	IgnoreUnusedVars: true,

	Resolver: func(ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
		// Stub implementation for create_bundle.
		return DefaultMetadata{}, nil
	},
}
