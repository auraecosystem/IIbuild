// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package gen provides gen subcommand.
package gen

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/google/subcommands"

	"go.chromium.org/build/gong/gn"
	"go.chromium.org/build/gong/gn/build"
	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/build/ninjawriter"
	"go.chromium.org/build/gong/ui"
)

// Command implements gen subcommand.
type Command struct {
	gn.CommonFlags
}

func (*Command) Name() string     { return "gen" }
func (*Command) Synopsis() string { return "Generate Ninja files." }
func (*Command) Usage() string {
	return `gn gen <out_dir>

  Generates ninja files from the current tree and puts them in the given output
  directory.

  Not implemented yet, won't actually work.`
}
func (h *Command) SetFlags(f *flag.FlagSet) {
	h.SetCommonFlags(f)
}

func (h *Command) genOneDir(dir string) error {
	start := time.Now()

	setup := build.NewSetup()
	if err := setup.DoSetup(dir, true, &h.CommonFlags); err != nil {
		return err
	}

	toolchains := make(map[environment.Label]*graph.Toolchain)
	ninjaRulesByToolchain := make(map[environment.Label][]string)
	for item, err := range setup.Items() {
		if err != nil {
			return fmt.Errorf("build failed: %w", err)
		}
		switch i := item.(type) {
		case *graph.Target:
			var sb strings.Builder
			if err := ninjawriter.WriteTarget(&sb, i, &setup.BuildSettings); err != nil {
				return fmt.Errorf("write target failed: %w", err)
			}
			tcLabel := i.Label().ToolchainLabel()
			ninjaRulesByToolchain[tcLabel] = append(ninjaRulesByToolchain[tcLabel], sb.String())
		case *graph.Toolchain:
			toolchains[i.Label()] = i
		}
	}

	if err := ninjawriter.WriteNinjaFiles(toolchains, ninjaRulesByToolchain, &setup.BuildSettings); err != nil {
		return fmt.Errorf("write ninja files failed: %w", err)
	}

	elapsed := time.Since(start)
	targetsCollected := 0
	for ninjaRules := range maps.Values(ninjaRulesByToolchain) {
		targetsCollected += len(ninjaRules)
	}
	// TODO: get count of loaded files from fs.InputFileManager somehow?
	// TODO: color?
	fmt.Printf(`Done. Made %d targets from ?? files in %dms`, targetsCollected, elapsed.Milliseconds())
	fmt.Println()

	return nil
}

func (h *Command) Execute(ctx context.Context, f *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	for _, dir := range f.Args() {
		if err := h.genOneDir(dir); err != nil {
			if e, ok := errors.AsType[ui.PresentableError](err); ok {
				fmt.Fprint(os.Stderr, ui.FormatError(e))
				return subcommands.ExitFailure
			}
			fmt.Fprintf(os.Stderr, "gen failed with error: %v\n", err)
			return subcommands.ExitFailure
		}
	}
	return subcommands.ExitSuccess
}
