// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/subcommands"
)

func TestCmd_Execute(t *testing.T) {
	const ninjaFileContent = `
rule cxx
  command = clang++ -c ${in} -o ${out}
build obj/foo.o: cxx foo.cc
`
	const dummySourceContent = `int main() { return 0; }`

	testCases := []struct {
		name       string
		targetName string
		setup      func(t *testing.T, dir string)
		want       subcommands.ExitStatus
	}{
		{
			name:       "valid target",
			targetName: "obj/foo.o",
			setup: func(t *testing.T, dir string) {
				// Helper function to write a file, failing the test on error.
				writeFile := func(path, content string) {
					t.Helper()
					if err := os.WriteFile(path, []byte(content), 0644); err != nil {
						t.Fatalf("Failed to write %s: %v", path, err)
					}
				}

				// Write the virtual build environment.
				writeFile(filepath.Join(dir, "build.ninja"), ninjaFileContent)
				writeFile(filepath.Join(dir, "foo.cc"), dummySourceContent)
				writeFile(filepath.Join(dir, ".siso_config"), "{}")
				writeFile(filepath.Join(dir, ".siso_filegroups"), "{}")
			},
			want: subcommands.ExitSuccess,
		},
		{
			name:       "target not found",
			targetName: "obj/bar.o", // This target does not exist in build.ninja
			setup: func(t *testing.T, dir string) {
				// We only need the build.ninja file for this test.
				if err := os.WriteFile(filepath.Join(dir, "build.ninja"), []byte(ninjaFileContent), 0644); err != nil {
					t.Fatalf("Failed to write build.ninja: %v", err)
				}
			},
			want: subcommands.ExitFailure, // Expect failure as the target is not found.
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Set up the test environment in a temporary directory.
			tempDir := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, tempDir)
			}

			// Execute the command under test.
			c := &Command{}
			flagSet := flag.NewFlagSet("test", flag.ContinueOnError)
			c.SetFlags(flagSet)

			if err := flagSet.Set("C", tempDir); err != nil {
				t.Fatalf("Failed to set -C flag: %v", err)
			}
			if err := flagSet.Parse([]string{tc.targetName}); err != nil {
				t.Fatalf("Failed to parse arguments: %v", err)
			}

			got := c.Execute(t.Context(), flagSet)

			// Verify the outcome.
			if got != tc.want {
				t.Errorf("Cmd.Execute() returned exit code %v, want %v", got, tc.want)
			}
		})
	}
}
