package rules

type Provider interface {
	// A unique identifier for the type of provider
	Kind() string
}

// Immplements provider
// https://bazel.build/rules/lib/providers/DefaultInfo
// DefaultInfo is the only type that actually needs to be accessible from go.
// All other providers are only used by starlark.
type DefaultInfo struct {
	executable *File
	files      []*File
	runfiles   Runfiles
}
