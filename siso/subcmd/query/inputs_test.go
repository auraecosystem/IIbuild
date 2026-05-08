// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package query

import (
	"bytes"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestInputs(t *testing.T) {
	buildNinja := `
rule myrule
  command = echo ${in} > ${out}
build a: myrule b.stamp c
build b.stamp: phony d
`

	for _, tc := range []struct {
		name       string
		args       []string
		want       string
		wantErr    string
		buildNinja string
	}{
		{
			name: "recursive",
			args: []string{"a"},
			want: `c
d
`,
		},
		{
			name: "direct",
			args: []string{"-direct", "a"},
			want: `c
d
`,
		},
		{
			name: "path-to-d",
			args: []string{"-path_to", "d", "a"},
			want: `a -> b.stamp -> d
`,
		},
		{
			name: "direct-path-to-d",
			args: []string{"-direct", "-path_to", "d", "a"},
			want: `a -> b.stamp -> d
`,
		},
		{
			name: "direct-path-to-d-real-intermediate",
			args: []string{"-direct", "-path_to", "d", "a"},
			want: "", // b.stamp is not phony, so d is not traversed. Nothing is printed.
			buildNinja: `
rule myrule
  command = echo ${in} > ${out}
build a: myrule b.stamp c
build b.stamp: myrule d
`,
		},
		{
			name:    "path-to-not-found",
			args:    []string{"-path_to", "nonexistent.file", "a"},
			wantErr: `path_to target not found in build graph or deps log: "nonexistent.file"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)

			ninjaContent := buildNinja
			if tc.buildNinja != "" {
				ninjaContent = tc.buildNinja
			}
			err := os.WriteFile("build.ninja", []byte(ninjaContent), 0644)
			if err != nil {
				t.Fatal(err)
			}

			var buf bytes.Buffer
			c := &inputsCommand{w: &buf}
			flagSet := flag.NewFlagSet("inputs", flag.ContinueOnError)
			c.SetFlags(flagSet)
			err = flagSet.Parse(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			err = c.run(t.Context(), flagSet.Args())
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error %q, got %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(buf.String(), tc.want); diff != "" {
				t.Errorf("query inputs diff -want +got:\n%s", diff)
			}
		})
	}
}
