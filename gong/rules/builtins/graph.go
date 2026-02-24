package builtins

// Graph implements siso Graph interface.
type Graph struct {
	packages map[string]Lazy[Package]
}

// Making pretty heavy use of pseudocode in this package, since 90% of the real package would be error handling.

func (g *Graph) Lookup(name string) iter.Seq[*File] {
	if name.EndsWith("^") {
		return g.LookupReverseDeps(name[:-1])
	}
	return g.LookupLabel(Label(name)) or g.LookupFile(name)
}

func (g *Graph) LookupLabel(label *Label) (*Target, error) {
	return g.packages[label.package].Load().targets[label.name].Load()
}

func (g *Graph) LookupFile(path string) (*File, error){
	// Bazel has the rather convenient assumption (convenient for the build system at least) that a file can only map to a specific package.
	// GN has no such assumption, so //foo:bar could generate `gen/baz/blah`
	// However, 99% of the time users do the exactly that.
	// So if the user tries to compile `obj/foo/bar/baz.o, we try:
	// [//foo/bar:baz, //foo/bar:*, //foo:*, //:*]
	// If none of these match, we fall back to iterating through all output files.
}

func (g *Graph) LookupReverseDeps(path string) iter.Seq[*File] {
	// This inherently disallows partial evaluation, since to know what actions depend on this file, we need to know all actions.
	for _, file := g.OutputFiles() {
		if file.DirectlyDependsOn(path) {
			yield file
		}
	}
}

func (g *Graph) OutputFiles() iter.seq[*File] {
	for _, pkg := g.packages {
		yield from pkg.Load().OutputFiles()
	}
}