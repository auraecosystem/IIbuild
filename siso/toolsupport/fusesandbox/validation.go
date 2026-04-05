// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fusesandbox

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ValidationResult holds the results of post-execution validation
// comparing observed file accesses against declared inputs/outputs.
type ValidationResult struct {
	// UndeclaredInputs are files read that were not in declared inputs.
	UndeclaredInputs []string
	// UndeclaredOutputs are files written that were not in declared outputs.
	UndeclaredOutputs []string
	// UnusedInputs are declared inputs that were never read.
	UnusedInputs []string
}

// HasViolations returns true if any hard violations were found.
// Unused inputs and undeclared outputs are informational warnings, not violations.
func (r *ValidationResult) HasViolations() bool {
	return len(r.UndeclaredInputs) > 0
}

// HasWarnings returns true if any informational warnings were found.
func (r *ValidationResult) HasWarnings() bool {
	return len(r.UndeclaredOutputs) > 0 || len(r.UnusedInputs) > 0
}

// Error returns a formatted message for all violations and warnings.
func (r *ValidationResult) Error() string {
	if !r.HasViolations() && !r.HasWarnings() {
		return ""
	}
	var b strings.Builder
	b.WriteString("FUSE sandbox dependency violations:\n")
	if len(r.UndeclaredInputs) > 0 {
		fmt.Fprintf(&b, "  undeclared inputs (read but not in deps):\n")
		for _, f := range r.UndeclaredInputs {
			fmt.Fprintf(&b, "    + %s\n", f)
		}
	}
	if len(r.UndeclaredOutputs) > 0 {
		fmt.Fprintf(&b, "  undeclared outputs (written but not in outputs):\n")
		for _, f := range r.UndeclaredOutputs {
			fmt.Fprintf(&b, "    + %s\n", f)
		}
	}
	if len(r.UnusedInputs) > 0 {
		fmt.Fprintf(&b, "  unused inputs (declared but never read):\n")
		for _, f := range r.UnusedInputs {
			fmt.Fprintf(&b, "    - %s\n", f)
		}
	}
	return b.String()
}

// shouldIgnore returns true if the path should be excluded from
// validation (e.g., Python cache files, siso metadata).
func shouldIgnore(path string, ignoreRE *regexp.Regexp) bool {
	if strings.Contains(path, "/__pycache__/") {
		return true
	}
	if strings.HasSuffix(path, ".pyc") {
		return true
	}
	if strings.HasSuffix(path, ".cache") && strings.Contains(path, "__jinja2_") {
		return true
	}
	if strings.Contains(path, "/.siso/") || strings.HasSuffix(path, "/.siso") {
		return true
	}
	if strings.Contains(path, "/siso.") && strings.Contains(path, "INFO") {
		return true
	}
	if ignoreRE != nil && ignoreRE.MatchString(path) {
		return true
	}
	return false
}

// Validate compares observed reads/writes against declared inputs/outputs.
//
// Parameters:
//   - observedReads: files opened during execution (from AccessRecorder),
//     workspace-relative
//   - declaredInputs: inputs declared by the build step, workspace-relative
//   - writtenFiles: files found in overlayfs upper dir, relative to out dir
//   - declaredOutputs: outputs declared by the build step, workspace-relative
//   - outDir: the output directory prefix (workspace-relative)
//   - ignorePattern: optional regex for paths to ignore
func Validate(
	observedReads []string,
	declaredInputs []string,
	writtenFiles []string,
	declaredOutputs []string,
	outDir string,
	ignorePattern string,
) *ValidationResult {
	var ignoreRE *regexp.Regexp
	if ignorePattern != "" {
		var err error
		ignoreRE, err = regexp.Compile(ignorePattern)
		if err != nil {
			// If the pattern is invalid, proceed without it.
			ignoreRE = nil
		}
	}

	result := &ValidationResult{}

	// Build set of declared inputs for O(1) lookup.
	// Some declared inputs are directories (e.g. sysroot, toolchain
	// filegroups). Collect those as prefixes so that files under
	// them are considered declared.
	declaredInputSet := make(map[string]bool, len(declaredInputs))
	var declaredInputPrefixes []string
	for _, p := range declaredInputs {
		declaredInputSet[p] = true
		// Heuristic: entries without a '.' in the last path
		// component are likely directories. Also treat "." itself
		// as a prefix (current directory).
		if p == "." || !strings.Contains(p[strings.LastIndex(p, "/")+1:], ".") {
			declaredInputPrefixes = append(declaredInputPrefixes, p+"/")
		}
	}

	// Build set of declared outputs for O(1) lookup.
	declaredOutputSet := make(map[string]bool, len(declaredOutputs))
	for _, p := range declaredOutputs {
		declaredOutputSet[p] = true
	}

	// Check observed reads against declared inputs.
	readSet := make(map[string]bool, len(observedReads))
	for _, path := range observedReads {
		readSet[path] = true
		if shouldIgnore(path, ignoreRE) {
			continue
		}
		if declaredInputSet[path] || declaredOutputSet[path] {
			continue
		}
		// Check if the path falls under a declared directory prefix.
		covered := false
		for _, prefix := range declaredInputPrefixes {
			if strings.HasPrefix(path, prefix) {
				covered = true
				break
			}
		}
		if !covered {
			result.UndeclaredInputs = append(result.UndeclaredInputs, path)
		}
	}

	// Check written files against declared outputs.
	// Written files from overlayfs are relative to the out dir, so
	// prefix them with outDir for comparison against declared outputs.
	for _, path := range writtenFiles {
		fullPath := path
		if outDir != "" {
			fullPath = outDir + "/" + path
		}
		if shouldIgnore(fullPath, ignoreRE) {
			continue
		}
		if !declaredOutputSet[fullPath] {
			result.UndeclaredOutputs = append(result.UndeclaredOutputs, fullPath)
		}
	}

	// Check declared inputs that were never read (unused).
	for _, path := range declaredInputs {
		if shouldIgnore(path, ignoreRE) {
			continue
		}
		if !readSet[path] {
			result.UnusedInputs = append(result.UnusedInputs, path)
		}
	}

	sort.Strings(result.UndeclaredInputs)
	sort.Strings(result.UndeclaredOutputs)
	sort.Strings(result.UnusedInputs)
	return result
}
