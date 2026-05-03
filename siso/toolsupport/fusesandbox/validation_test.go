// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fusesandbox

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// declaredFn returns a predicate that matches the same semantics as the
// previous declaredInputs slice + directory-prefix heuristic: an entry
// without a '.' in its last path component is treated as a directory
// prefix.
func declaredFn(declared []string) func(string) bool {
	exact := make(map[string]bool, len(declared))
	var prefixes []string
	for _, p := range declared {
		exact[p] = true
		if p == "." || !strings.Contains(p[strings.LastIndex(p, "/")+1:], ".") {
			prefixes = append(prefixes, p+"/")
		}
	}
	return func(path string) bool {
		if exact[path] {
			return true
		}
		for _, pfx := range prefixes {
			if strings.HasPrefix(path, pfx) {
				return true
			}
		}
		return false
	}
}

func TestValidatePure(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc", "src/a.h"},
		declaredFn([]string{"src/a.cc", "src/a.h"}),
		[]string{"obj/a.o"},
		[]string{"out/Release/obj/a.o"},
		"out/Release",
		"",
	)
	if result.HasViolations() {
		t.Errorf("expected no violations, got: %s", result.Error())
	}
}

func TestValidateUndeclaredInput(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc", "src/a.h", "src/secret.h"},
		declaredFn([]string{"src/a.cc", "src/a.h"}),
		[]string{"obj/a.o"},
		[]string{"out/Release/obj/a.o"},
		"out/Release",
		"",
	)
	if got, want := result.UndeclaredInputs, []string{"src/secret.h"}; !cmp.Equal(got, want) {
		t.Errorf("UndeclaredInputs = %v, want %v", got, want)
	}
	if len(result.UndeclaredOutputs) != 0 {
		t.Errorf("UndeclaredOutputs = %v, want empty", result.UndeclaredOutputs)
	}
}

func TestValidateUndeclaredOutput(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc"},
		declaredFn([]string{"src/a.cc"}),
		[]string{"obj/a.o", "obj/a.dwo"},
		[]string{"out/Release/obj/a.o"},
		"out/Release",
		"",
	)
	if got, want := result.UndeclaredOutputs, []string{"out/Release/obj/a.dwo"}; !cmp.Equal(got, want) {
		t.Errorf("UndeclaredOutputs = %v, want %v", got, want)
	}
}

func TestValidateIgnorePatterns(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc", "src/__pycache__/foo.pyc", "src/gen/__jinja2_.cache"},
		declaredFn([]string{"src/a.cc"}),
		nil,
		nil,
		"out/Release",
		"",
	)
	if result.HasViolations() {
		t.Errorf("expected no violations after ignoring cache files, got: %s", result.Error())
	}
}

func TestValidateIgnoreCustomPattern(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc", "src/generated/foo.stamp"},
		declaredFn([]string{"src/a.cc"}),
		nil,
		nil,
		"out/Release",
		`\.stamp$`,
	)
	if result.HasViolations() {
		t.Errorf("expected no violations with custom ignore, got: %s", result.Error())
	}
}

func TestValidateDirectoryInput(t *testing.T) {
	// A declared input that is a directory should cover files under it.
	// e.g. sysroot declared as "build/linux/sysroot" should cover
	// "build/linux/sysroot/usr/include/stdio.h".
	result := Validate(
		[]string{"src/a.cc", "build/linux/sysroot/usr/include/stdio.h", "third_party/llvm/bin/clang"},
		declaredFn([]string{"src/a.cc", "build/linux/sysroot", "third_party/llvm"}),
		[]string{"obj/a.o"},
		[]string{"out/Release/obj/a.o"},
		"out/Release",
		"",
	)
	if len(result.UndeclaredInputs) != 0 {
		t.Errorf("UndeclaredInputs = %v, want empty (files under declared dirs)", result.UndeclaredInputs)
	}
}

func TestValidateReadingOwnOutput(t *testing.T) {
	// An action that reads a file also listed as its output
	// (e.g., incremental linking) should not flag it.
	result := Validate(
		[]string{"src/a.cc", "out/Release/obj/a.o"},
		declaredFn([]string{"src/a.cc"}),
		[]string{"obj/a.o"},
		[]string{"out/Release/obj/a.o"},
		"out/Release",
		"",
	)
	if len(result.UndeclaredInputs) != 0 {
		t.Errorf("UndeclaredInputs = %v, want empty (reading own output)", result.UndeclaredInputs)
	}
}

func TestValidateErrorFormat(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc", "src/extra.h"},
		declaredFn([]string{"src/a.cc", "src/unused.h"}),
		[]string{"obj/surprise.o"},
		[]string{},
		"out/Release",
		"",
	)
	err := result.Error()
	if err == "" {
		t.Fatal("expected non-empty error")
	}
	for _, want := range []string{"undeclared inputs", "src/extra.h", "undeclared outputs", "surprise.o"} {
		if !strings.Contains(err, want) {
			t.Errorf("Error() missing %q:\n%s", want, err)
		}
	}
}
