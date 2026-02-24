package rules

// Args encapsulates a list of arguments to be passed to an action in a memory-efficient way.
// Args can be either strings or be formatted.
// See https://bazel.build/rules/lib/builtins/Args.html
type Args struct {
	// I'm not sure exactly how we want to represent Arg. May require looking at the java implementation in bazel for inspiration.
  args []Arg
}

// The following methods correspond to bazel's args.add* methods.
// However, bazel's implementation heavily relies on default values to completely change the behaviour, which go does not have.
func (a *Args) Add(x Stringer, format string) {
}

type AddAllOpts struct{}
func (a *Args) AddAll(xs []Stringer, format ...string, opts AddAllOpts) {
}

type AddJoinOpts struct{}
func (a *Args) AddJoined(xs []Stringer, separator string, opts AddJoinOpts) {}

// Action represents an action in the build graph.
// Formally, it is a command that takes some inputs and produces some outputs.
// See https://bazel.build/rules/lib/builtins/Action
type Action struct {
	executable *File
	inputs     []*File
	args       []Args
	env        map[string]string
	outputs    []*File
}
