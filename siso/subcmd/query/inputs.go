// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package query

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/subcommands"

	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/toolsupport/ninjautil"
)

const inputsUsage = `list inputs required to build given targets.

 $ siso query inputs -C <dir> [flags] <targets>

By default, it lists all inputs recursively.
If -direct is specified, it lists only the direct inputs of the targets.
If -include_deps is specified, it also includes inputs recorded in the deps log file (such as header files).
If -path_to is specified, it shows the dependency path from targets to the specified file instead of listing the inputs.
`

func (*inputsCommand) Name() string {
	return "inputs"
}

func (*inputsCommand) Synopsis() string {
	return "list inputs required to build given targets"
}

func (*inputsCommand) Usage() string {
	return inputsUsage
}

type inputsCommand struct {
	w        io.Writer
	outDir   ninjabuild.DirFlag
	stateDir string
	fname    string

	includeDeps bool
	depsLogFile string

	direct bool   // list only direct inputs of the targets.
	pathTo string // show dependency path from targets to this file.
}

func (c *inputsCommand) SetFlags(flagSet *flag.FlagSet) {
	c.outDir.RegisterFlags(flagSet)
	flagSet.StringVar(&c.stateDir, "state_dir", ".", "state directory (relative to -C)")
	flagSet.StringVar(&c.fname, "f", "build.ninja", "input build filename (relative to -C)")
	flagSet.BoolVar(&c.includeDeps, "include_deps", false, "include inputs recorded in deps log file")
	flagSet.StringVar(&c.depsLogFile, "deps_log", ".siso_deps", "deps log filename (relative to -C, -stateDir)")
	flagSet.BoolVar(&c.direct, "direct", false, "list only direct inputs of the targets")
	flagSet.StringVar(&c.pathTo, "path_to", "", "show dependency path from targets to this file")
}

func (c *inputsCommand) Execute(ctx context.Context, flagSet *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	if c.w == nil {
		c.w = os.Stdout
	}
	err := c.run(ctx, flagSet.Args())
	if err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			fmt.Fprintf(os.Stderr, "%v\n%s\n", err, inputsUsage)
			return subcommands.ExitUsageError
		default:
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return subcommands.ExitFailure
		}
	}
	return subcommands.ExitSuccess
}

func (c *inputsCommand) run(ctx context.Context, args []string) error {
	state := ninjautil.NewState()
	p := ninjautil.NewManifestParser(state)
	_, _, _, err := ninjabuild.InitDir(ctx, c.outDir)
	if err != nil {
		return err
	}
	err = p.Load(ctx, c.fname)
	if err != nil {
		return err
	}
	var depsLog *ninjabuild.DepsLog
	if c.includeDeps {
		depsLogFile := filepath.Join(c.stateDir, c.depsLogFile)
		depsLog, err = ninjabuild.NewDepsLog(ctx, depsLogFile)
		if err != nil {
			return fmt.Errorf("failed to load deps log: %w\nYou would need to build once?", err)
		}
	}
	if c.pathTo != "" {
		// Verify if the target file exists in either the build graph (Ninja manifest)
		// or the deps log (cached header dependencies) before beginning traversal.
		found := false
		if _, ok := state.LookupNodeByPath(c.pathTo); ok {
			found = true
		}
		if !found && depsLog != nil {
			numPaths := depsLog.NumPaths()
			for i := range numPaths {
				path, err := depsLog.Path(i)
				if err == nil && path == c.pathTo {
					found = true
					break
				}
			}
		}
		if !found {
			return fmt.Errorf("path_to target not found in build graph or deps log: %q", c.pathTo)
		}
	}
	nodes, err := state.Targets(args)
	if err != nil {
		return err
	}
	targets := make([]string, 0, len(nodes))
	for _, n := range nodes {
		targets = append(targets, n.Path())
	}
	g := &inputsGraph{
		w:            c.w,
		state:        state,
		depsLog:      depsLog,
		seen:         make(map[string]bool),
		nonRecursive: c.direct,
		pathTo:       c.pathTo,
	}
	isTargets := make(map[string]bool)
	for _, t := range targets {
		isTargets[t] = true
		err := g.Traverse(ctx, t)
		if err != nil {
			return err
		}
	}
	if c.pathTo != "" {
		// If path_to is specified, we only print the dependency path and skip
		// printing the final flat list of inputs.
		return nil
	}
	var inputs []string
	for t := range g.seen {
		if isTargets[t] {
			continue
		}
		if n, ok := state.LookupNodeByPath(t); ok {
			// Exclude phony targets themselves from the output list as they are not real files.
			if inEdge, ok := n.InEdge(); ok && inEdge.IsPhony() {
				continue
			}
		}
		inputs = append(inputs, t)
	}
	sort.Strings(inputs)
	for _, in := range inputs {
		fmt.Fprintln(c.w, in)
	}
	return nil
}

type inputsGraph struct {
	w            io.Writer
	state        *ninjautil.State
	depsLog      *ninjabuild.DepsLog
	seen         map[string]bool
	nonRecursive bool     // direct flag.
	pathTo       string   // path_to flag.
	currentPath  []string // DFS stack to trace the dependency path.
}

type targetNotFoundError struct {
	target string
}

func (e targetNotFoundError) Error() string {
	return fmt.Sprintf("target not found: %q", e.target)
}

func (g *inputsGraph) Traverse(ctx context.Context, target string) error {
	// Push the current target onto the path stack.
	g.currentPath = append(g.currentPath, target)
	defer func() {
		// Pop the target when leaving.
		g.currentPath = g.currentPath[:len(g.currentPath)-1]
	}()

	// If we reached the path_to target, print the tracked path.
	if g.seen[target] {
		return nil
	}
	g.seen[target] = true

	// If we reached the path_to target, print the tracked path and return.
	if g.pathTo != "" && target == g.pathTo {
		fmt.Fprintln(g.w, strings.Join(g.currentPath, " -> "))
		return nil
	}
	n, ok := g.state.LookupNodeByPath(target)
	if !ok {
		return targetNotFoundError{target: target}
	}
	edge, ok := n.InEdge()
	if !ok {
		return nil
	}
	for _, in := range edge.Inputs() {
		p := in.Path()
		if inEdge, ok := in.InEdge(); ok && inEdge.IsPhony() {
			// Always traverse phony targets to expand them to real files,
			// even if nonRecursive is set.
			err := g.Traverse(ctx, p)
			if err != nil {
				return err
			}
			continue
		}
		if g.pathTo != "" && p == g.pathTo {
			// If the input is the target file we are tracing, traverse it even if nonRecursive is set
			// so that we can print the full path to it.
			err := g.Traverse(ctx, p)
			if err != nil {
				return err
			}
			continue
		}
		if g.nonRecursive {
			g.seen[p] = true
			continue
		}
		err := g.Traverse(ctx, p)
		if err != nil {
			return err
		}
	}
	if g.depsLog == nil {
		return nil
	}
	var deps []string
	var err error
	switch edge.Binding("deps") {
	case "gcc", "msvc":
		deps, _, err = g.depsLog.RetrievePaths(ctx, target)
		if err != nil {
			return fmt.Errorf("deps log for target not found %q: %w", target, err)
		}
	default:
		// TODO: read depfile?
	}
	if len(deps) == 0 {
		return nil
	}
	for _, dep := range deps {
		err := g.Traverse(ctx, dep)
		if _, ok := errors.AsType[targetNotFoundError](err); ok {
			clog.Infof(ctx, "target for deps %q: implicit header?", dep)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}
