package rules

// File represents a file in the build graph. This can be either a source file or a generated file.
// See https://bazel.build/rules/lib/builtins/File
type File struct {
	// nil if source file
	generator  *Action
	path       string
	executable bool
}

func (f *File) DirectlyDependsOn(path string) {
	return any([dep.path == path for dep in f.generator.files])
}