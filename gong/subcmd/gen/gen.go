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
	"os"
	"strings"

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
	setup := build.NewSetup()
	if err := setup.DoSetup(dir, true, &h.CommonFlags); err != nil {
		return err
	}

	toolchains := make(map[environment.Label]*graph.Toolchain)
	targetsByToolchain := make(map[environment.Label][]*graph.Target)
	for item, err := range setup.Items() {
		if err != nil {
			return fmt.Errorf("build failed: %w", err)
		}
		switch i := item.(type) {
		case *graph.Target:
			// TODO: write this target's subninja out.
			fmt.Fprintf(os.Stderr, "DEBUG: collected target %s\n", i.Label().UserVisibleString(true))
			// Bucket this target by toolchain, so that when we write toolchains we can reference the subninjas.
			tcLabel := i.Label().ToolchainLabel()
			targetsByToolchain[tcLabel] = append(targetsByToolchain[tcLabel], i)
		case *graph.Toolchain:
			toolchains[i.Label()] = i
		}
	}

	// Collect subninjas to include in the root build.ninja.
	var rootSubninjas []string

	for tcLabel, targets := range targetsByToolchain {
		tc, ok := toolchains[tcLabel]
		if !ok {
			return fmt.Errorf("couldn't find toolchain %s", tcLabel.UserVisibleString(false))
		}

		// Toolchains form their own subdirectories if they are not the default toolchain.
		// For simplicity we'll just write every toolchain to its own file.
		tcName := tcLabel.Name
		if tcLabel.Dir.Path() != "//build/" {
			// e.g. //build:rust -> rust
			tcName = fmt.Sprintf("%s_%s", tcLabel.Dir.Path(), tcLabel.Name)
			// Need to sanitize the toolchain name for a file path.
			// Just a simple hack for now: replace slashes with underscores.
			// It would be better to use GN's toolchain output dir semantics later.
			tcName = strings.ReplaceAll(tcName, "/", "_")
			tcName = strings.ReplaceAll(tcName, ":", "_")
		}

		tcNinjaPath := fmt.Sprintf("%s/toolchain_%s.ninja", dir, tcName)
		tcFile, err := os.Create(tcNinjaPath)
		if err != nil {
			return fmt.Errorf("failed to create toolchain %s: %w", tcNinjaPath, err)
		}
		
		var tcSubninjas []string
		for _, t := range targets {
			// E.g. //hello_world/src:hello_world -> obj/hello_world/src/hello_world.ninja
			// Note: GN's target output paths are a bit more complex. This is a simplified version
			// that uses the label directory without the leading '//'
			relDir := strings.TrimPrefix(t.Label().Dir.Path(), "//")
			targetNinjaRel := fmt.Sprintf("obj/%s%s.ninja", relDir, t.Label().Name)
			targetNinjaPath := fmt.Sprintf("%s/%s", dir, targetNinjaRel)
			
			if err := os.MkdirAll(fmt.Sprintf("%s/obj/%s", dir, relDir), 0755); err != nil {
				return fmt.Errorf("failed to create target dir: %w", err)
			}
			tFile, err := os.Create(targetNinjaPath)
			if err != nil {
				return fmt.Errorf("failed to create target %s: %w", targetNinjaPath, err)
			}
			
			if err := ninjawriter.WriteTarget(tFile, t, &setup.BuildSettings); err != nil {
				tFile.Close()
				return fmt.Errorf("failed to write target %s: %w", t.Label().UserVisibleString(false), err)
			}
			tFile.Close()
			tcSubninjas = append(tcSubninjas, targetNinjaRel)
		}

		if err := ninjawriter.WriteToolchain(tcFile, tc); err != nil {
			tcFile.Close()
			return fmt.Errorf("failed to write toolchain ninja: %w", err)
		}
		
		for _, subninja := range tcSubninjas {
			fmt.Fprintf(tcFile, "subninja %s\n", subninja)
		}
		tcFile.Close()

		rootSubninjas = append(rootSubninjas, fmt.Sprintf("toolchain_%s.ninja", tcName))
	}

	buildNinjaPath := fmt.Sprintf("%s/build.ninja", dir)
	buildFile, err := os.Create(buildNinjaPath)
	if err != nil {
		return fmt.Errorf("failed to create build.ninja: %w", err)
	}
	defer buildFile.Close()
	
	for _, subninja := range rootSubninjas {
		fmt.Fprintf(buildFile, "subninja %s\n", subninja)
	}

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
