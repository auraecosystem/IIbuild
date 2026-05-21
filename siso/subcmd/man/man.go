// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package man provides the man subcommand to generate man pages.
package man

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/google/subcommands"
)

// Cmd returns the Command for the `man` subcommand.
func Cmd() subcommands.Command {
	return &Command{}
}

// Command implements man subcommand.
type Command struct {
	out string
}

func (*Command) Name() string     { return "man" }
func (*Command) Synopsis() string { return "generates man page for siso" }
func (*Command) Usage() string {
	return `man [-out <file>]:
  Generates a man page for siso and its subcommands in troff format.
`
}
func (c *Command) SetFlags(f *flag.FlagSet) {
	f.StringVar(&c.out, "out", "", "output file path (default stdout)")
}

// Execute runs the command.
func (c *Command) Execute(ctx context.Context, f *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	if f.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "positional arguments not expected")
		return subcommands.ExitUsageError
	}

	// Print to stdout by default, unless output file is specified with -out.
	w := os.Stdout
	if c.out != "" {
		file, err := os.Create(c.out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to create output file: %v\n", err)
			return subcommands.ExitFailure
		}
		defer func() {
			if err := file.Close(); err != nil {
				fmt.Fprintf(os.Stderr, "failed to close output file: %v\n", err)
			}
		}()
		w = file
	}

	writeMan(w, subcommands.DefaultCommander, flag.CommandLine)
	return subcommands.ExitSuccess
}

func writeMan(w io.Writer, cdr *subcommands.Commander, globalFlags *flag.FlagSet) {
	// Print header.
	fmt.Fprint(w, `.TH SISO 1 "" "Siso Manual"
.SH NAME
siso \- Ninja-compatible build system optimized for remote execution.
.SH SYNOPSIS
.B siso
[\fIglobal flags\fR]
.I command
[\fIarguments\fR]
`)

	// Print description.
	fmt.Fprintln(w, ".SH DESCRIPTION")
	writeEscapedBlock(w, `Siso is a build tool that aims to significantly speed up Chromium and Android builds.
It is designed as a drop-in replacement for Ninja, allowing it to be used without requiring changes to developers' workflows.

Siso natively runs build actions on Remote Build Execution (RBE) and optimizes performance by avoiding stat, disk, and network I/O as much as possible.
It reduces resource consumption by sharing a single process memory space, and collects detailed performance metrics for build actions, enabling analysis via cloud tracing and profiling tools.`)

	// Print global flags.
	fmt.Fprintln(w, ".SH GLOBAL FLAGS")
	globalFlags.VisitAll(func(f *flag.Flag) {
		fmt.Fprintln(w, ".TP")
		fmt.Fprintf(w, `\fB\-%s\fR`, escapeManLine(f.Name))
		if f.DefValue != "" {
			fmt.Fprintf(w, `=\fI%s\fR`, escapeManLine(f.DefValue))
		}
		fmt.Fprintln(w)
		writeEscapedBlock(w, f.Usage)
	})

	// Collect subcommands by group.
	groups := make(map[string][]subcommands.Command)
	cdr.VisitCommands(func(g *subcommands.CommandGroup, cmd subcommands.Command) {
		name := ""
		if g != nil {
			name = g.Name()
		}
		groups[name] = append(groups[name], cmd)
	})
	for _, cmds := range groups {
		// Sort subcommands alphabetically within each group.
		slices.SortFunc(cmds, func(a, b subcommands.Command) int {
			return strings.Compare(a.Name(), b.Name())
		})
	}

	// Print subcommands.
	// First, print subcommands in known predefined groups.
	fmt.Fprintln(w, ".SH SUBCOMMANDS")
	groupOrder := []string{"", "reapi", "investigation", "auth", "debugging", "internal-helper", "command-help"}
	seenGroups := make(map[string]bool)
	for _, name := range groupOrder {
		cmds, ok := groups[name]
		if !ok || len(cmds) == 0 {
			continue
		}
		seenGroups[name] = true
		printGroup(w, name, cmds)
	}

	// Print subcommands that were not in the predefined groups.
	var remainingGroups []string
	for name := range groups {
		if !seenGroups[name] {
			remainingGroups = append(remainingGroups, name)
		}
	}
	slices.Sort(remainingGroups)
	for _, name := range remainingGroups {
		printGroup(w, name, groups[name])
	}
}

func printGroup(w io.Writer, name string, cmds []subcommands.Command) {
	if name == "" {
		name = "Main Commands"
	}
	fmt.Fprintf(w, ".SS %s\n", strings.ToUpper(name))
	for _, cmd := range cmds {
		// Command name.
		fmt.Fprintln(w, ".TP")
		fmt.Fprintf(w, `\fB%s\fR \- %s`+"\n", cmd.Name(), escapeManLine(cmd.Synopsis()))

		// Command usage.
		usage := cmd.Usage()
		if usage != "" {
			fmt.Fprintln(w, ".RS")
			fmt.Fprintln(w, ".PP")
			writeEscapedBlock(w, usage)

			// Print flags if any.
			fs := flag.NewFlagSet(cmd.Name(), flag.ContinueOnError)
			cmd.SetFlags(fs)
			hasFlags := false
			fs.VisitAll(func(*flag.Flag) { hasFlags = true })
			if hasFlags {
				fmt.Fprintln(w, ".PP")
				fmt.Fprintln(w, "Flags:")
				fs.VisitAll(func(f *flag.Flag) {
					fmt.Fprintf(w, `.IP "\fB\-%s\fR`, escapeManLine(f.Name))
					if f.DefValue != "" {
						fmt.Fprintf(w, `=\fI%s\fR`, escapeManLine(f.DefValue))
					}
					fmt.Fprintln(w, `" 4`)
					writeEscapedBlock(w, f.Usage)
				})
			}
			fmt.Fprintln(w, ".RE")
		}
	}
}

// escapeManLine escapes special characters for printing in a man page.
// (i.e. escape for troff format)
//
// Specifically:
//   - Backslashes \ need to be escaped to \\.
//   - Hyphens - are escaped \- so they render as minus signs (important for flags)
//     and to prevent the man page viewer from auto-hyphenating words.
//   - Lines starting with '.' or "'" (which denote control commands in man page format)
//     are prefixed with a zero-width space `\&` to ensure they're treated as literal text.
func escapeManLine(line string) string {
	line = strings.ReplaceAll(line, `\`, `\\`)
	line = strings.ReplaceAll(line, "-", `\-`)
	if strings.HasPrefix(line, ".") || strings.HasPrefix(line, "'") {
		return `\&` + line
	}
	return line
}

// writeEscapedBlock writes a multi-line block of text to the writer,
// ensuring each line is properly escaped for the man page.
// It replaces empty lines (or lines with only whitespace) with the man page
// paragraph macro (.PP) to preserve paragraph breaks in the output.
func writeEscapedBlock(w io.Writer, text string) {
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			fmt.Fprintln(w, ".PP")
		} else {
			fmt.Fprintln(w, escapeManLine(line))
		}
	}
}
