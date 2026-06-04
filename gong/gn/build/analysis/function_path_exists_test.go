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
	"go.chromium.org/build/gong/ui"
)

func TestPathExistsFunction(t *testing.T) {
	tempDir := t.TempDir()
	err := os.WriteFile(filepath.Join(tempDir, "file.txt"), []byte("content"), 0644)
	if err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}
	err = os.Mkdir(filepath.Join(tempDir, "some-dir"), 0755)
	if err != nil {
		t.Fatalf("failed to create test dir: %v", err)
	}
	err = os.WriteFile(filepath.Join(tempDir, "some-dir", "foo.txt"), []byte("foo"), 0644)
	if err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}

	buildSettings := &environment.BuildSettings{
		RootPath: tempDir,
	}
	srcDir, err := fs.MakeSourceDir("//some-dir/")
	if err != nil {
		t.Fatalf("failed to make source dir: %v", err)
	}

	scope := resolve.NewScope(
		&scopeContext{
			settings:  NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{})),
			sourceDir: srcDir,
		},
		nil,
	)

	tempDirSlash := filepath.ToSlash(tempDir)
	if !strings.HasPrefix(tempDirSlash, "/") {
		tempDirSlash = "/" + tempDirSlash
	}

	f := pathExistsFunction{}

	for _, tc := range []struct {
		name    string
		args    []resolve.Value
		wantVal bool
		wantErr bool
		errMsg  string
		errHelp string
	}{
		{
			name:    "root directory",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("//")},
			wantVal: true,
		},
		{
			name:    "some-dir relative to root",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("//some-dir")},
			wantVal: true,
		},
		{
			name:    "some-dir trailing slash relative to root",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("//some-dir/")},
			wantVal: true,
		},
		{
			name:    "some-dir parent relative path",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("../some-dir")},
			wantVal: true,
		},
		{
			name:    "file inside some-dir relative to root",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("//some-dir/foo.txt")},
			wantVal: true,
		},
		{
			name:    "file inside some-dir relative to current dir",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("foo.txt")},
			wantVal: true,
		},
		{
			name:    "system absolute root",
			args:    []resolve.Value{resolve.NewOriginlessStringValue(tempDirSlash)},
			wantVal: true,
		},
		{
			name:    "system absolute file path",
			args:    []resolve.Value{resolve.NewOriginlessStringValue(tempDirSlash + "/some-dir/foo.txt")},
			wantVal: true,
		},
		{
			name:    "non-existent relative to root",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("//bar")},
			wantVal: false,
		},
		{
			name:    "non-existent relative to current dir",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("bar")},
			wantVal: false,
		},
		{
			name:    "zero arguments",
			args:    []resolve.Value{},
			wantErr: true,
			errMsg:  "Wrong number of arguments for path_exists. Expected 1.",
		},
		{
			name: "multiple arguments",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("a"),
				resolve.NewOriginlessStringValue("b"),
			},
			wantErr: true,
			errMsg:  "Wrong number of arguments for path_exists. Expected 1.",
		},
		{
			name:    "integer argument type",
			args:    []resolve.Value{resolve.NewOriginlessIntegerValue(123)},
			wantErr: true,
			errMsg:  "path_exists requires a string argument.",
		},
		{
			name:    "list argument type",
			args:    []resolve.Value{resolve.NewOriginlessListValue([]resolve.Value{resolve.NewOriginlessStringValue("a")})},
			wantErr: true,
			errMsg:  "path_exists requires a string argument.",
		},
		{
			name:    "empty string path",
			args:    []resolve.Value{resolve.NewOriginlessStringValue("")},
			wantErr: true,
			errMsg:  "Empty file path.",
			errHelp: "You can't use empty strings as file paths.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			val, err := f.Run(scope, nil, tc.args)
			gotErr := err != nil
			if gotErr != tc.wantErr {
				t.Fatalf("Run() got err = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantErr {
				var presentableErr ui.PresentableError
				if !errors.As(err, &presentableErr) {
					t.Fatalf("expected presentable error, got: %T (%v)", err, err)
				}
				if presentableErr.Message() != tc.errMsg {
					t.Errorf("error Message() = %q; want %q", presentableErr.Message(), tc.errMsg)
				}
				if tc.errHelp != "" && presentableErr.HelpText() != tc.errHelp {
					t.Errorf("error HelpText() = %q; want %q", presentableErr.HelpText(), tc.errHelp)
				}
				return
			}
			got, err := resolve.AsValue[*resolve.BooleanValue](val)
			if err != nil {
				t.Fatalf("expected boolean value, got: %T (%v)", val, val)
			}
			if got.Value() != tc.wantVal {
				t.Errorf("path_exists() = %v; want %v", got.Value(), tc.wantVal)
			}
		})
	}
}
