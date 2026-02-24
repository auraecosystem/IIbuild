package rules

// Package represents a BUILD.gn file.
type Package struct {
	path string

	// Scope contains everything that is accessible to the targets when they are evaluated.
	// This includes variables and templates defined in gni files.
	scope Scope

	// When a BUILD.gn file is executed, we don't evaluate the targets.
	// Instead, we store 
	targets map[string]Lazy[Target]
}

func (p *Package) OutputFiles() iter.Seq[*File] {
	for _, target := range p.Targets {
		for _, file := range target.Load().providers[DefaultInfo].files {
			yield file
		}
	}
}