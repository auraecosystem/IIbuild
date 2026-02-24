package rules

// See https://bazel.build/rules/lib/builtins/runfiles
// In bazel, runfiles does a little bit more than wrapping depset[file].
// Thus, it provides a slightly different API.
// We don't intend to support that in the foreseeable future, but provide the runfiles API for bazel compatibility.
type Runfiles struct {
	files Depset[File]
}
