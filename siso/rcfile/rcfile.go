// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package rcfile implements parsing and loading of .sisorc configuration files.
//
// The .sisorc file format is similar to .bazelrc:
//
//	# Comments start with #
//	startup -credential_helper=luci-auth
//	common -project=my-project
//	ninja -verbose -local_jobs=8
//
// Line format: <qualifier> <flag> [<flag> ...]
//   - startup: global/top-level flags (before the command word)
//   - common: applied to every subcommand; unknown flags silently skipped
//   - <command>: applied only to that specific subcommand
//
// Line continuation with \ at end of line is supported.
package rcfile

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"
)

// Entry is a single parsed line from an RC file.
type Entry struct {
	// Qualifier is the command qualifier: "startup", "common", or a command name like "ninja".
	Qualifier string
	// Args are the flag arguments on this line.
	Args []string
	// File is the path to the RC file this entry came from.
	File string
	// Line is the 1-based line number in the RC file.
	Line int
}

// Config holds parsed entries from one or more RC files.
type Config struct {
	entries []Entry
}

// NewConfig creates a Config from the given entries.
func NewConfig(entries []Entry) *Config {
	return &Config{entries: entries}
}

// StartupArgs returns all args from "startup" entries, in file order.
func (c *Config) StartupArgs() []string {
	if c == nil {
		return nil
	}
	var args []string
	for _, e := range c.entries {
		if e.Qualifier == "startup" {
			args = append(args, e.Args...)
		}
	}
	return args
}

// CommandArgs returns the combined args from "common" and command-specific
// entries for the given command name. Common args are filtered against the
// provided FlagSet — only flags recognized by the FlagSet are included.
// This matches Bazel's behavior where "common" silently ignores flags
// not applicable to the current command.
//
// For command-specific entries, all flags must be recognized by the FlagSet.
// An error is returned for unknown flags, including the source file and line.
func (c *Config) CommandArgs(name string, fs *flag.FlagSet) ([]string, error) {
	if c == nil {
		return nil, nil
	}
	var args []string
	for _, e := range c.entries {
		switch e.Qualifier {
		case "common":
			for _, arg := range e.Args {
				flagName := extractFlagName(arg)
				if flagName != "" && fs.Lookup(flagName) != nil {
					args = append(args, arg)
				}
			}
		case name:
			for _, arg := range e.Args {
				flagName := extractFlagName(arg)
				if flagName == "" {
					return nil, fmt.Errorf("%s:%d: invalid flag %q in %s section", e.File, e.Line, arg, name)
				}
				if fs.Lookup(flagName) == nil {
					return nil, fmt.Errorf("%s:%d: unknown flag -%s in %s section", e.File, e.Line, flagName, name)
				}
			}
			args = append(args, e.Args...)
		}
	}
	return args, nil
}

// ParseFile parses a single .sisorc file and returns its entries.
func ParseFile(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries []Entry
	scanner := bufio.NewScanner(f)
	lineNum := 0
	var continued string

	for scanner.Scan() {
		lineNum++
		line := scanner.Text()

		// Handle line continuation.
		if trimmed, ok := strings.CutSuffix(line, `\`); ok {
			continued += trimmed + " "
			continue
		}
		if continued != "" {
			line = continued + line
			continued = ""
		}

		// Strip inline comments: a '#' preceded by whitespace or at
		// the start of the line begins a comment. This allows '#'
		// inside flag values (e.g., -flag=val#2) but still supports
		// trailing comments (e.g., -flag=val  # comment).
		if idx := strings.Index(line, "#"); idx == 0 {
			line = ""
		} else if idx > 0 && line[idx-1] == ' ' || idx > 0 && line[idx-1] == '\t' {
			line = line[:idx]
		}

		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("%s:%d: line must have a qualifier and at least one flag", path, lineNum)
		}

		entries = append(entries, Entry{
			Qualifier: fields[0],
			Args:      fields[1:],
			File:      path,
			Line:      lineNum,
		})
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	// Unterminated line continuation.
	if continued != "" {
		return nil, fmt.Errorf("%s:%d: unterminated line continuation", path, lineNum)
	}

	return entries, nil
}

// extractFlagName extracts the flag name from a flag argument.
// For example:
//
//	"-project=foo"  → "project"
//	"--verbose"     → "verbose"
//	"-C"            → "C"
//	"not-a-flag"    → ""
func extractFlagName(arg string) string {
	if !strings.HasPrefix(arg, "-") {
		return ""
	}
	name := strings.TrimLeft(arg, "-")
	if idx := strings.Index(name, "="); idx >= 0 {
		name = name[:idx]
	}
	return name
}
