package rules

// Label represents a label in the build graph.
// See https://bazel.build/rules/lib/builtins/Label
// Here we intentionally differ from bazel by including a toolchain in the label.
// GN is more easily represented in bazel form by, rather than including transitions, just having different labels for different toolchains.
// When cross-compiling, you can "transition" by simply rewriting the labels.
// And if you want to support cfg = "exec", for example, you can just have that rewrite the labels for you to set the toolchain on the label.
type Label struct {
	// Must be filled
	name      string
	// If empty, the label is relative and thus refers to the current package.
	// Note that "//" is the root package.
	package string
	// If nil, refers to the default toolchain.
	toolchain *Label
}
