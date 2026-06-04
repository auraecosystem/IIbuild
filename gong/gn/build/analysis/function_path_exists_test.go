// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/resolve"
)

func TestPathExistsFunction(t *testing.T) {
	tempDir := t.TempDir()
	err := os.Mkdir(filepath.Join(tempDir, "some-dir"), 0755)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(filepath.Join(tempDir, "some-dir", "foo.txt"), []byte("foo"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	tempDirSlash := filepath.ToSlash(tempDir)
	if !strings.HasPrefix(tempDirSlash, "/") {
		tempDirSlash = "/" + tempDirSlash
	}

	for _, tc := range []struct {
		curDir  fs.SourceDir
		path    string
		wantVal bool
	}{
		{
			path:    "//",
			wantVal: true,
		},
		{
			path:    "//some-dir",
			wantVal: true,
		},
		{
			path:    "//some-dir/",
			wantVal: true,
		},
		{
			path:    "../some-dir",
			wantVal: true,
		},
		{
			path:    "//some-dir/foo.txt",
			wantVal: true,
		},
		{
			path:    "foo.txt",
			wantVal: true,
		},
		{
			path:    tempDirSlash,
			wantVal: true,
		},
		{
			path:    tempDirSlash + "/some-dir/foo.txt",
			wantVal: true,
		},
		{
			path:    "//bar",
			wantVal: false,
		},
		{
			path:    "bar",
			wantVal: false,
		},
	} {
		t.Run(tc.path, func(t *testing.T) {
			curDir := tc.curDir
			if curDir.Empty() {
				curDir = mustDir(t, "//some-dir/")
			}
			scope := resolve.NewScope(
				&scopeContext{
					settings: NewSettings(
						&environment.BuildSettings{
							RootPath: tempDir,
						},
						NewImportManager(&fs.InputFileManager{}),
					),
					sourceDir: curDir,
				},
				nil,
			)

			val, err := pathExistsFunction{}.Run(scope, nil, []resolve.Value{resolve.NewOriginlessStringValue(tc.path)})
			if err != nil {
				t.Fatalf("Run() got unexpected error: %v", err)
			}

			got, err := resolve.AsValue[*resolve.BooleanValue](val)
			if err != nil {
				t.Fatalf("expected boolean value, got: %T (%v)", val, val)
			}
			if got.Value() != tc.wantVal {
				t.Errorf("path_exists(%q) = %v; want %v", tc.path, got.Value(), tc.wantVal)
			}
		})
	}
}

func TestPathExistsFunction_Errors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []resolve.Value
		wantErr any
	}{
		{
			name:    "zero",
			args:    []resolve.Value{},
			wantErr: &resolve.ArgumentCountError{},
		},
		{
			name: "multiple",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("a"),
				resolve.NewOriginlessStringValue("b"),
			},
			wantErr: &resolve.ArgumentCountError{},
		},
		{
			name:    "integer",
			args:    []resolve.Value{resolve.NewOriginlessIntegerValue(123)},
			wantErr: &resolve.TypeError{},
		},
		{
			name:    "list",
			args:    []resolve.Value{resolve.NewOriginlessListValue([]resolve.Value{resolve.NewOriginlessStringValue("a")})},
			wantErr: &resolve.TypeError{},
		},
		{
			name:    "empty",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("")},
			wantErr: &resolve.TypeError{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := resolve.NewScope(
				&scopeContext{
					settings: NewSettings(
						&environment.BuildSettings{},
						NewImportManager(&fs.InputFileManager{}),
					),
				},
				nil,
			)

			_, err := pathExistsFunction{}.Run(scope, nil, tc.args)
			if err == nil {
				t.Fatalf("Run() expected error %T, got nil", tc.wantErr)
			}

			if !errors.As(err, tc.wantErr) {
				t.Errorf("Run() got error = %v (%T), wantErr %T", err, err, tc.wantErr)
			}
		})
	}
}
