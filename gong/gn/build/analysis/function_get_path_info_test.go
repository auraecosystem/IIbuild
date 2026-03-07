// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestGetPathInfoFunction(t *testing.T) {
	f := getPathInfoFunction{}

	buildDir := mustDir(t, "//out/Debug/")
	defaultToolchain := environment.Label{
		Dir:  mustDir(t, "//toolchain/"),
		Name: "default",
	}
	buildSettings := &environment.BuildSettings{
		BuildDir:         buildDir,
		DefaultToolchain: defaultToolchain,
	}

	for _, tc := range []struct {
		name      string
		input     string
		what      string
		sourceDir fs.SourceDir
		want      string
		wantErr   bool
	}{
		// File
		{name: "file normal", input: "foo/bar.txt", what: "file", want: "bar.txt"},
		{name: "file simple", input: "bar.txt", what: "file", want: "bar.txt"},
		{name: "file absolute", input: "/bar.txt", what: "file", want: "bar.txt"},
		{name: "file directory", input: "foo/", what: "file", want: ""},
		{name: "file source root", input: "//", what: "file", want: ""},
		{name: "file system root", input: "/", what: "file", want: ""},

		// Name
		{name: "name normal", input: "foo/bar.txt", what: "name", want: "bar"},
		{name: "name dot", input: "bar.", what: "name", want: "bar"},
		{name: "name empty dot txt", input: "/.txt", what: "name", want: ""},
		{name: "name directory", input: "foo/", what: "name", want: ""},
		{name: "name source root", input: "//", what: "name", want: ""},
		{name: "name system root", input: "/", what: "name", want: ""},

		// Extension
		{name: "extension normal", input: "foo/bar.txt", what: "extension", want: "txt"},
		{name: "extension dot", input: "bar.", what: "extension", want: ""},
		{name: "extension dot txt", input: "/.txt", what: "extension", want: "txt"},
		{name: "extension directory", input: "f.oo/", what: "extension", want: ""},
		{name: "extension source root", input: "//", what: "extension", want: ""},
		{name: "extension system root", input: "/", what: "extension", want: ""},

		// Dir
		{name: "dir normal", input: "foo/bar.txt", what: "dir", want: "foo"},
		{name: "dir simple", input: "bar.txt", what: "dir", want: "."},
		{name: "dir nested", input: "foo/bar/baz", what: "dir", want: "foo/bar"},
		{name: "dir source absolute directory", input: "//foo/", what: "dir", want: "//foo"},
		{name: "dir source root", input: "//", what: "dir", want: "//."},
		{name: "dir system absolute directory", input: "/foo/", what: "dir", want: "/foo"},
		{name: "dir system root", input: "/", what: "dir", want: "/."},

		// AbsPath (Note "current dir" is "//src/foo/")
		{name: "abspath normal", input: "foo/bar.txt", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "//src/foo/foo/bar.txt"},
		{name: "abspath simple", input: "bar.txt", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "//src/foo/bar.txt"},
		{name: "abspath directory", input: "bar/", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "//src/foo/bar/"},
		{name: "abspath already source absolute", input: "//foo", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "//foo"},
		{name: "abspath already source absolute directory", input: "//foo/", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "//foo/"},
		{name: "abspath source root", input: "//", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "//"},
		{name: "abspath system absolute", input: "/foo", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "/foo"},
		{name: "abspath system absolute directory", input: "/foo/", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "/foo/"},
		{name: "abspath system root", input: "/", what: "abspath", sourceDir: mustDir(t, "//src/foo/"), want: "/"},

		// OutDir (Note build dir is "//out/Debug/")
		{name: "out_dir file in relative dir", input: "foo/bar.txt", what: "out_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/obj/src/foo/foo"},
		{name: "out_dir relative directory", input: "bar/", what: "out_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/obj/src/foo/bar"},
		{name: "out_dir dot", input: ".", what: "out_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/obj/src/foo"},
		{name: "out_dir file", input: "bar", what: "out_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/obj/src/foo"},
		{name: "out_dir source absolute file", input: "//foo/bar.txt", what: "out_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/obj/foo"},
		{name: "out_dir system absolute file", input: "/foo/bar.txt", what: "out_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/obj/ABS_PATH/foo"},

		// GenDir
		{name: "gen_dir file in relative dir", input: "foo/bar.txt", what: "gen_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/gen/src/foo/foo"},
		{name: "gen_dir relative directory", input: "bar/", what: "gen_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/gen/src/foo/bar"},
		{name: "gen_dir dot", input: ".", what: "gen_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/gen/src/foo"},
		{name: "gen_dir file", input: "bar", what: "gen_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/gen/src/foo"},
		{name: "gen_dir source absolute file", input: "//foo/bar.txt", what: "gen_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/gen/foo"},
		{name: "gen_dir system absolute file", input: "/foo/bar.txt", what: "gen_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/gen/ABS_PATH/foo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{}))
			settings.toolchainLabel = defaultToolchain

			curDir := tc.sourceDir
			if curDir.Empty() {
				curDir = mustDir(t, "//")
			}
			scope := resolve.NewScope(
				&scopeContext{
					settings:  settings,
					sourceDir: curDir,
				},
				nil,
				nil,
			)

			callNode := &parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "get_path_info"),
			}

			args := []resolve.Value{
				resolve.NewOriginlessStringValue(tc.input),
				resolve.NewOriginlessStringValue(tc.what),
			}

			got, err := f.Run(scope, callNode, args)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Run(...) error = %v; wantErr %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if got.RawGNString() != tc.want {
				t.Errorf("get_path_info(%q, %q) = %q; want %q", tc.input, tc.what, got.RawGNString(), tc.want)
			}
		})
	}
}
