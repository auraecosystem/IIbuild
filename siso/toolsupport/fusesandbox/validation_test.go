// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fusesandbox

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestValidatePure(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc", "src/a.h"},
		[]string{"src/a.cc", "src/a.h"},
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
		[]string{"src/a.cc", "src/a.h"},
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
	if len(result.UnusedInputs) != 0 {
		t.Errorf("UnusedInputs = %v, want empty", result.UnusedInputs)
	}
}

func TestValidateUndeclaredOutput(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc"},
		[]string{"src/a.cc"},
		[]string{"obj/a.o", "obj/a.dwo"},
		[]string{"out/Release/obj/a.o"},
		"out/Release",
		"",
	)
	if got, want := result.UndeclaredOutputs, []string{"out/Release/obj/a.dwo"}; !cmp.Equal(got, want) {
		t.Errorf("UndeclaredOutputs = %v, want %v", got, want)
	}
}

func TestValidateUnusedInput(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc"},
		[]string{"src/a.cc", "src/unused.h"},
		[]string{"obj/a.o"},
		[]string{"out/Release/obj/a.o"},
		"out/Release",
		"",
	)
	if got, want := result.UnusedInputs, []string{"src/unused.h"}; !cmp.Equal(got, want) {
		t.Errorf("UnusedInputs = %v, want %v", got, want)
	}
}

func TestValidateIgnorePatterns(t *testing.T) {
	result := Validate(
		[]string{"src/a.cc", "src/__pycache__/foo.pyc", "src/gen/__jinja2_.cache"},
		[]string{"src/a.cc"},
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
		[]string{"src/a.cc"},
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
		[]string{"src/a.cc", "build/linux/sysroot", "third_party/llvm"},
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
		[]string{"src/a.cc"},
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
		[]string{"src/a.cc", "src/unused.h"},
		[]string{"obj/surprise.o"},
		[]string{},
		"out/Release",
		"",
	)
	err := result.Error()
	if err == "" {
		t.Fatal("expected non-empty error")
	}
	for _, want := range []string{"undeclared inputs", "src/extra.h", "undeclared outputs", "surprise.o", "unused inputs", "src/unused.h"} {
		if !strings.Contains(err, want) {
			t.Errorf("Error() missing %q:\n%s", want, err)
		}
	}
}
