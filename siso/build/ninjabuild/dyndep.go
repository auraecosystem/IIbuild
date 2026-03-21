// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninjabuild

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"iter"
	"strings"

	log "github.com/golang/glog"

	"go.chromium.org/build/siso/o11y/clog"
)

// dyndepInputs returns dep inputs discovered via dyndep for the step.
// If the step has no dyndep binding, returns an empty iterator.
// If the dyndep file doesn't exist yet (first build), returns an empty iterator.
func dyndepInputs(ctx context.Context, s *StepDef, dyndepFile string) (iter.Seq[string], error) {
	df := s.globals.path.MaybeFromWD(ctx, dyndepFile)
	_, err := s.globals.hashFS.Stat(ctx, s.globals.path.ExecRoot, df)
	if err != nil {
		// Dyndep file doesn't exist yet (first build). No deps to check.
		if log.V(1) {
			clog.Infof(ctx, "dyndep file %s not found: %v", dyndepFile, err)
		}
		return func(yield func(string) bool) {}, nil
	}
	outputs := s.edge.Outputs()
	if len(outputs) == 0 {
		return func(yield func(string) bool) {}, nil
	}
	output := outputs[0].Path()
	fsys := s.globals.hashFS.FileSystem(ctx, s.globals.path.ExecRoot)
	deps, err := parseDyndepInputs(fsys, df, output)
	if err != nil {
		if log.V(1) {
			clog.Infof(ctx, "dyndep parse %s: %v", dyndepFile, err)
		}
		return func(yield func(string) bool) {}, nil
	}
	if log.V(1) {
		clog.Infof(ctx, "dyndep %s: %d deps", dyndepFile, len(deps))
	}
	return func(yield func(string) bool) {
		for _, in := range deps {
			in = s.globals.path.MaybeFromWD(ctx, in)
			if !yield(in) {
				return
			}
		}
	}, nil
}

// parseDyndepInputs parses a dyndep file and returns the implicit inputs
// for the given output path. The dyndep file format is:
//
//	ninja_dyndep_version = 1
//	build <outputs> [| <implicit_outputs>]: dyndep [| <implicit_inputs>] [|| <order_only>]
func parseDyndepInputs(fsys fs.FS, fname string, output string) ([]string, error) {
	data, err := fs.ReadFile(fsys, fname)
	if err != nil {
		return nil, err
	}
	return parseDyndepInputsFromBytes(data, output)
}

// parseDyndepInputsFromBytes parses dyndep content and returns implicit
// inputs for the given output.
func parseDyndepInputsFromBytes(data []byte, output string) ([]string, error) {
	hasVersion := false
	var deps []string
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		// Check for version line.
		if bytes.HasPrefix(line, []byte("ninja_dyndep_version")) {
			parts := bytes.SplitN(line, []byte("="), 2)
			if len(parts) == 2 {
				ver := bytes.TrimSpace(parts[1])
				if string(ver) != "1" {
					return nil, fmt.Errorf("unsupported ninja_dyndep_version: %s", ver)
				}
				hasVersion = true
			}
			continue
		}
		// Parse build statement.
		if !bytes.HasPrefix(line, []byte("build ")) {
			continue
		}
		line = line[len("build "):]
		// Split on ": dyndep" to get outputs and inputs.
		colonIdx := bytes.Index(line, []byte(": dyndep"))
		if colonIdx < 0 {
			continue
		}
		outputsPart := line[:colonIdx]
		inputsPart := line[colonIdx+len(": dyndep"):]

		// Check if any of the outputs match. Outputs are before the
		// colon, with implicit outputs after |.
		explicitOutputs := outputsPart
		if pipeIdx := bytes.Index(outputsPart, []byte(" | ")); pipeIdx >= 0 {
			explicitOutputs = outputsPart[:pipeIdx]
		}
		if !matchesOutput(string(explicitOutputs), output) {
			continue
		}

		// Extract implicit inputs (after | but before ||).
		inputsPart = bytes.TrimSpace(inputsPart)
		if len(inputsPart) == 0 {
			continue
		}
		// There might be "| implicit" and "|| order-only" sections.
		// We want the implicit inputs (after first |, before ||).
		if inputsPart[0] != '|' {
			continue
		}
		inputsPart = inputsPart[1:]
		if len(inputsPart) > 0 && inputsPart[0] == '|' {
			// This is || (order-only), no implicit inputs.
			continue
		}
		// Everything up to || is implicit inputs.
		implicit := inputsPart
		if ooIdx := bytes.Index(inputsPart, []byte("||")); ooIdx >= 0 {
			implicit = inputsPart[:ooIdx]
		}
		for _, dep := range strings.Fields(string(implicit)) {
			deps = append(deps, dep)
		}
	}
	if !hasVersion {
		return nil, fmt.Errorf("missing ninja_dyndep_version in %s", string(data))
	}
	return deps, nil
}

// matchesOutput checks if the space-separated outputs string contains
// the given output path.
func matchesOutput(outputs, output string) bool {
	for _, o := range strings.Fields(outputs) {
		if o == output {
			return true
		}
	}
	return false
}
