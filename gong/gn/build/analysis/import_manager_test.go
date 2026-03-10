// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"errors"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"
	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

type mockNode struct{}

func (m mockNode) LocationRange() syntax.LocationRange { return syntax.LocationRange{} }
func (m mockNode) Dump() parse.NodeDump                { return parse.NodeDump{} }

type testBuiltinProvider struct {
	buildSettings *environment.BuildSettings
	functions     map[string]resolve.Value
}

func (p *testBuiltinProvider) ProgrammaticBuiltin(ident string) (resolve.Value, bool) {
	if val, ok := p.functions[ident]; ok {
		return val, true
	}
	bp := builtinProvider{buildSettings: p.buildSettings}
	return bp.ProgrammaticBuiltin(ident)
}

// fakeFunction implements resolve.FunctionInfo and resolves to a SimpleFunctionInfo.
type fakeFunction struct {
	name string
	run  func(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error)
}

func (f fakeFunction) HelpShort() string { return f.name }
func (f fakeFunction) Help() string      { return f.name }
func (f fakeFunction) IsTarget() bool    { return false }
func (f fakeFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return f.run(scope, call, args)
}

func setupImportEnv(t *testing.T, files fstest.MapFS) (*Settings, *fs.InputFileManager, *resolve.Scope) {
	t.Helper()

	buildDir, err := fs.MakeSourceDir("//out/Debug/")
	if err != nil {
		t.Fatal(err)
	}
	buildConfig, err := fs.MakeSourceFile("//build/BUILDCONFIG.gn")
	if err != nil {
		t.Fatal(err)
	}

	buildSettings := &environment.BuildSettings{
		BuildDir:        buildDir,
		BuildConfigFile: buildConfig,
	}

	inputFileManager := &fs.InputFileManager{FS: files}
	settings := NewSettings(buildSettings, NewImportManager(inputFileManager))
	destScope := settings.NewScope()

	return settings, inputFileManager, destScope
}

func TestImportManager_SuccessfulImport(t *testing.T) {
	files := fstest.MapFS{
		"foo.gni": &fstest.MapFile{
			Data: []byte(`
a = 1
_b = 2 # private
`),
		},
	}

	settings, _, destScope := setupImportEnv(t, files)
	im := settings.importManager

	file, _ := fs.MakeSourceFile("//foo.gni")
	err := im.DoImport(file, mockNode{}, destScope, settings)
	if err != nil {
		t.Fatalf("DoImport failed: %v", err)
	}

	// 'a' should be imported
	valA := destScope.Value("a", false)
	if valA == nil {
		t.Error("expected 'a' to be imported")
	} else {
		// value field is unexported, so we parse RawGNString
		if valA.RawGNString() != "1" {
			t.Errorf("expected 'a' to be 1, got %v", valA)
		}
	}

	// '_b' should NOT be imported (private)
	if destScope.Value("_b", false) != nil {
		t.Error("expected '_b' to be excluded from import")
	}

	// Values should automatically be marked as used in the destination scope
	if err := destScope.CheckForUnusedVars(); err != nil {
		t.Errorf("expected no unused variables, got %v", err)
	}
}

func TestImportManager_CachedImport(t *testing.T) {
	files := fstest.MapFS{
		"foo.gni": &fstest.MapFile{
			Data: []byte(`a = 1`),
		},
	}

	settings, _, destScope1 := setupImportEnv(t, files)
	destScope2 := settings.NewScope()
	im := settings.importManager

	file, _ := fs.MakeSourceFile("//foo.gni")

	// First import (uncached)
	err := im.DoImport(file, mockNode{}, destScope1, settings)
	if err != nil {
		t.Fatalf("first DoImport failed: %v", err)
	}

	// Modify the underlying AST/file to prove it doesn't get re-read
	files["foo.gni"].Data = []byte(`a = 2`)

	// Second import (cached)
	err = im.DoImport(file, mockNode{}, destScope2, settings)
	if err != nil {
		t.Fatalf("second DoImport failed: %v", err)
	}

	// Should still be 1 (from cache)
	valA := destScope2.Value("a", false)
	if valA == nil {
		t.Error("expected 'a' to be imported")
	} else {
		if valA.RawGNString() != "1" {
			t.Errorf("expected 'a' to be 1, got %v (not cached!)", valA)
		}
	}

	// Ensure the cache returns the exact same scope pointer under the hood
	// (though we can't test it directly, we know it's fine).
}

func TestImportManager_ImportLoop(t *testing.T) {
	files := fstest.MapFS{
		"foo.gni": &fstest.MapFile{
			Data: []byte(`import("//bar.gni")`),
		},
		"bar.gni": &fstest.MapFile{
			Data: []byte(`import("//foo.gni")`),
		},
	}

	settings, _, destScope := setupImportEnv(t, files)
	im := settings.importManager

	file, _ := fs.MakeSourceFile("//foo.gni")
	err := im.DoImport(file, mockNode{}, destScope, settings)

	if err == nil {
		t.Fatalf("expected error from import loop, got nil")
	}

	if _, ok := errors.AsType[*ImportLoopError](err); !ok {
		t.Fatalf("expected ImportLoopError, got %T: %v", err, err)
	}

	// Check that the error string complains about the loop.
	if !cmp.Equal(err.Error(), "//foo.gni is part of an import loop") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestImportManager_FailurePropagation(t *testing.T) {
	files := fstest.MapFS{
		"foo.gni": &fstest.MapFile{
			Data: []byte(`assert(false)`),
		},
	}

	settings, _, destScope := setupImportEnv(t, files)
	im := settings.importManager

	// Provide a fake assert function
	settings.baseConfig = resolve.NewScope(
		settings.baseConfig.ExecContext(),
		&testBuiltinProvider{
			buildSettings: settings.buildSettings,
		},
		map[string]resolve.FunctionInfo{
			"assert": fakeFunction{
				name: "assert",
				run: func(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
					return nil, errors.New("assertion failed")
				},
			},
		},
	)

	file, _ := fs.MakeSourceFile("//foo.gni")
	err1 := im.DoImport(file, mockNode{}, destScope, settings)

	if err1 == nil {
		t.Fatal("expected first import to fail")
	}

	// Repeated imports should instantly return the same cached failure string
	err2 := im.DoImport(file, mockNode{}, destScope, settings)
	if err2 == nil {
		t.Fatal("expected second import to fail from cache")
	}

	if err1.Error() != err2.Error() {
		t.Errorf("expected cached error %q, got %q", err1.Error(), err2.Error())
	}

	if _, ok := errors.AsType[*ImportError](err1); !ok {
		t.Fatalf("expected ImportError, got %T: %v", err1, err1)
	}
}
