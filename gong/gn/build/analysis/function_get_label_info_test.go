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

func TestGetLabelInfoFunction(t *testing.T) {
	f := getLabelInfoFunction{}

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
		label     string
		what      string
		sourceDir fs.SourceDir
		want      string
		wantErr   bool
	}{
		// Bad input
		{name: "bad input what", label: ":name", what: "incorrect_value", want: ""},
		{name: "bad input label", label: "", what: "name", want: ""},

		// Name
		{name: "name implicit", label: ":name", what: "name", want: "name"},
		{name: "name explicit", label: "//foo/bar:name", what: "name", want: "name"},
		{name: "name with toolchain", label: "//foo/bar:name(//other:tc)", what: "name", want: "name"},

		// Dir
		{name: "dir implicit", label: ":name", what: "dir", sourceDir: mustDir(t, "//src/foo/"), want: "//src/foo"},
		{name: "dir explicit", label: "//foo/bar:baz", what: "dir", want: "//foo/bar"},
		{name: "dir with toolchain", label: "//foo/bar:baz(//other:tc)", what: "dir", want: "//foo/bar"},

		// RootOutDir
		{name: "root_out_dir implicit", label: ":name", what: "root_out_dir", want: "//out/Debug"},
		{name: "root_out_dir with random toolchain", label: ":name(//toolchain:random)", what: "root_out_dir", want: "//out/Debug/random"},

		// RootGenDir
		{name: "root_gen_dir implicit", label: ":name", what: "root_gen_dir", want: "//out/Debug/gen"},
		{name: "root_gen_dir with default toolchain", label: ":name(//toolchain:default)", what: "root_gen_dir", want: "//out/Debug/gen"},
		{name: "root_gen_dir with random toolchain", label: ":name(//toolchain:random)", what: "root_gen_dir", want: "//out/Debug/random/gen"},

		// TargetOutDir
		{name: "target_out_dir implicit", label: ":name", what: "target_out_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/obj/src/foo"},
		{name: "target_out_dir explicit default toolchain", label: "//foo:name(//toolchain:default)", what: "target_out_dir", want: "//out/Debug/obj/foo"},
		{name: "target_out_dir explicit random toolchain", label: "//foo:name(//toolchain:random)", what: "target_out_dir", want: "//out/Debug/random/obj/foo"},

		// TargetGenDir
		{name: "target_gen_dir implicit", label: ":name", what: "target_gen_dir", sourceDir: mustDir(t, "//src/foo/"), want: "//out/Debug/gen/src/foo"},
		{name: "target_gen_dir explicit default toolchain", label: "//foo:name(//toolchain:default)", what: "target_gen_dir", want: "//out/Debug/gen/foo"},
		{name: "target_gen_dir explicit random toolchain", label: "//foo:name(//toolchain:random)", what: "target_gen_dir", want: "//out/Debug/random/gen/foo"},

		// LabelNoToolchain
		{name: "label_no_toolchain implicit", label: ":name", what: "label_no_toolchain", sourceDir: mustDir(t, "//src/foo/"), want: "//src/foo:name"},
		{name: "label_no_toolchain explicit with toolchain", label: "//src/foo:name(//toolchain:random)", what: "label_no_toolchain", want: "//src/foo:name"},

		// LabelWithToolchain
		{name: "label_with_toolchain implicit", label: ":name", what: "label_with_toolchain", sourceDir: mustDir(t, "//src/foo/"), want: "//src/foo:name(//toolchain:default)"},
		{name: "label_with_toolchain explicit", label: ":name(//toolchain:random)", what: "label_with_toolchain", sourceDir: mustDir(t, "//src/foo/"), want: "//src/foo:name(//toolchain:random)"},

		// Toolchain
		{name: "toolchain implicit", label: ":name", what: "toolchain", want: "//toolchain:default"},
		{name: "toolchain explicit", label: ":name(//toolchain:random)", what: "toolchain", want: "//toolchain:random"},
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
				Function: syntax.MakeToken(syntax.TokenIdentifier, "get_label_info"),
			}

			args := []resolve.Value{
				resolve.NewOriginlessStringValue(tc.label),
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
				t.Errorf("get_label_info(%q, %q) = %q; want %q", tc.label, tc.what, got.RawGNString(), tc.want)
			}
		})
	}
}
