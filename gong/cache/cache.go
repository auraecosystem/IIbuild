package cache

// This is supposed to be roughly equivalent to skygraph, but I haven't really thought it out too much.
// The abstraction is relatively simple though, so for now treat it as such - an abstraction.

type digest int64

// A Cachable object can be in one of a few states
type Cachable interface {
	// The input key contains the direct inputs to the object. For example, a target's cache key would be the input attributes passed to starlark.
	InputKey() digest
	// The output key is some kind of hash of the value of the object.
	// This will often be hash([inputkey] + [dep.OutputKey() for dep in deps])
	OutputKey() digest
	// Deps is a set of dependencies this object depends on.
	// For example, to evaluate a starlark file that loads other starlark files, it 
	Deps() []Cachable
}

// A value needs to be evaluated if either its cache key has changed, or the cache key of any of its dependencies has changed.
type Lazy[T Cachable] struct {
	value *T
	// The OutputKey() of this T
	outputKey digest
	deps []Cachable
}

func (l *Lazy[T]) Load() *T {
}