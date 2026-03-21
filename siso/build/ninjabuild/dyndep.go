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
	"slices"
	"strings"

	log "github.com/golang/glog"

	"go.chromium.org/build/siso/o11y/clog"
)

// dyndepResult holds the parsed dyndep information for a build statement.
type dyndepResult struct {
	implicitInputs  []string
	implicitOutputs []string
}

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
	result, err := parseDyndepFromBytes(data, output)
	if err != nil {
		return nil, err
	}
	return result.implicitInputs, nil
}

// parseDyndepFromBytes parses dyndep content and returns the full result
// (implicit inputs and implicit outputs) for the given output.
func parseDyndepFromBytes(data []byte, output string) (*dyndepResult, error) {
	hasVersion := false
	result := &dyndepResult{}
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		// Check for version line.
		if bytes.HasPrefix(line, []byte("ninja_dyndep_version")) {
			_, val, ok := bytes.Cut(line, []byte("="))
			if ok {
				ver := bytes.TrimSpace(val)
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
		outputsPart, inputsPart, ok := bytes.Cut(line, []byte(": dyndep"))
		if !ok {
			continue
		}

		// Check if any of the outputs match. Outputs are before the
		// colon, with implicit outputs after |.
		explicitOutputs := outputsPart
		if before, after, ok := bytes.Cut(outputsPart, []byte(" | ")); ok {
			explicitOutputs = before
			// Extract implicit outputs.
			for out := range strings.FieldsSeq(string(after)) {
				result.implicitOutputs = append(result.implicitOutputs, out)
			}
		}
		if !matchesOutput(string(explicitOutputs), output) {
			// Reset implicit outputs for non-matching statements.
			result.implicitOutputs = result.implicitOutputs[:0]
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
		implicit, _, _ := bytes.Cut(inputsPart, []byte("||"))
		for dep := range strings.FieldsSeq(string(implicit)) {
			result.implicitInputs = append(result.implicitInputs, dep)
		}
	}
	if !hasVersion {
		return nil, fmt.Errorf("expected 'ninja_dyndep_version = ...'")
	}
	return result, nil
}

// ValidateDyndep validates the dyndep file for the step.
// It checks:
//   - dyndep file has a valid version header
//   - no dependency cycles (dyndep input is the same as a step output)
//   - no duplicate output ownership (dyndep implicit output is already
//     produced by another edge)
func (s *StepDef) ValidateDyndep(ctx context.Context) error {
	dyndepFile := s.edge.UnescapedBinding("dyndep")
	if dyndepFile == "" {
		return nil
	}
	df := s.globals.path.MaybeFromWD(ctx, dyndepFile)
	_, err := s.globals.hashFS.Stat(ctx, s.globals.path.ExecRoot, df)
	if err != nil {
		// Dyndep file doesn't exist yet. Nothing to validate.
		return nil
	}
	outputs := s.edge.Outputs()
	if len(outputs) == 0 {
		return nil
	}
	output := outputs[0].Path()
	fsys := s.globals.hashFS.FileSystem(ctx, s.globals.path.ExecRoot)
	data, err := fs.ReadFile(fsys, df)
	if err != nil {
		return fmt.Errorf("dyndep file %s: %w", dyndepFile, err)
	}
	result, err := parseDyndepFromBytes(data, output)
	if err != nil {
		return err
	}

	// Check for dependency cycles: if any implicit input matches
	// one of the step's outputs.
	outputSet := make(map[string]bool, len(outputs))
	for _, out := range outputs {
		outputSet[out.Path()] = true
	}
	for _, in := range result.implicitInputs {
		if outputSet[in] {
			return fmt.Errorf("dependency cycle: %s -> %s", output, in)
		}
	}

	// Check for duplicate output ownership: if any implicit output
	// is already produced by another edge.
	for _, implOut := range result.implicitOutputs {
		node, ok := s.globals.nstate.LookupNodeByPath(implOut)
		if !ok {
			continue
		}
		existingEdge, hasEdge := node.InEdge()
		if hasEdge && existingEdge != s.edge {
			return fmt.Errorf("multiple rules generate %s", implOut)
		}
	}

	return nil
}

// matchesOutput checks if the space-separated outputs string contains
// the given output path.
func matchesOutput(outputs, output string) bool {
	return slices.Contains(slices.Collect(strings.FieldsSeq(outputs)), output)
}
