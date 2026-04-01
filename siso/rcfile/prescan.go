// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package rcfile

import (
	"flag"
	"strings"
)

// PreScanResult holds the results of pre-scanning os.Args for RC
// control flags before flag.Parse() runs.
type PreScanResult struct {
	// SisoRCPath is the explicit RC file path from --sisorc.
	// If specified multiple times, the last value wins.
	SisoRCPath string
	// NoSystemRC is true if --nosystem_rc was specified.
	NoSystemRC bool
	// NoUserRC is true if --nouser_rc was specified.
	NoUserRC bool
	// NoProjectRC is true if --noproject_rc was specified.
	NoProjectRC bool
	// Dir is the working directory from the -C flag, or empty.
	Dir string
	// ConfigRepoDir is the config repo directory from the -config_repo_dir flag, or empty.
	ConfigRepoDir string
	// CommandName is the first non-flag argument (the subcommand name).
	CommandName string
}

// isBoolFlag reports whether the given flag is a boolean flag
// (i.e., it does not consume the next argument as a value).
func isBoolFlag(f *flag.Flag) bool {
	bf, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && bf.IsBoolFlag()
}

// PreScan scans command-line arguments (without the program name) to
// extract RC control flags, the -C directory, and the subcommand name.
// This runs before flag.Parse() so we can load RC files and inject
// their content into os.Args.
//
// globalFlags is used to determine which flags take a value argument
// (to avoid misidentifying flag values as command names). Pass
// flag.CommandLine from the caller.
func PreScan(args []string, globalFlags *flag.FlagSet) PreScanResult {
	var result PreScanResult

	for i := 0; i < len(args); i++ {
		arg := args[i]

		// Stop scanning at --.
		if arg == "--" {
			break
		}

		// Not a flag — this is the command name (or a positional arg).
		if !strings.HasPrefix(arg, "-") {
			if result.CommandName == "" {
				result.CommandName = arg
			}
			continue
		}

		// Strip leading dashes for flag name extraction.
		name, value, hasValue := parseFlagArg(arg)

		switch name {
		case "sisorc":
			if hasValue {
				result.SisoRCPath = value
			} else if i+1 < len(args) {
				i++
				result.SisoRCPath = args[i]
			}
		case "nosystem_rc":
			result.NoSystemRC = true
		case "nouser_rc":
			result.NoUserRC = true
		case "noproject_rc":
			result.NoProjectRC = true
		case "C":
			if hasValue {
				result.Dir = value
			} else if i+1 < len(args) {
				i++
				result.Dir = args[i]
			}
		case "config_repo_dir":
			if hasValue {
				result.ConfigRepoDir = value
			} else if i+1 < len(args) {
				i++
				result.ConfigRepoDir = args[i]
			}
		default:
			// Skip the next arg if this is a registered global flag that takes a value.
			if f := globalFlags.Lookup(name); f != nil && !hasValue && !isBoolFlag(f) {
				i++
			}
		}
	}

	return result
}

// parseFlagArg parses a flag argument like "-foo=bar" or "--foo" into
// the flag name, value (if any), and whether a value was present.
func parseFlagArg(arg string) (name, value string, hasValue bool) {
	s := strings.TrimLeft(arg, "-")
	if n, v, ok := strings.Cut(s, "="); ok {
		return n, v, true
	}
	return s, "", false
}
