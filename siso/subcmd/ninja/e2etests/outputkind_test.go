// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
)

// produce rule: forcibly emit ${kind} (file|dir|symlink) at ${out_path},
// regardless of what siso pre-created there.
const outputKindRule = `rule produce
  command = python3 ../../tools/produce.py --out=${out_path} --kind=${kind} --target=${target}

`

func writeOutputKindNinja(t *testing.T, dir, body string) {
	t.Helper()
	p := filepath.Join(dir, "out/siso/build.ninja")
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	content := outputKindRule + body + "\nbuild build.ninja: phony\n"
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func runOutputKindBuild(ctx context.Context, t *testing.T, dir string) error {
	t.Helper()
	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile:   ".siso_fs_state",
		OutputLocal: func(context.Context, string) bool { return true },
	})
	defer cleanup()
	_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
	return err
}

// TestBuild_OutputKindMismatch verifies that siso fails a step whose declared
// directory output (trailing slash) is produced as the wrong kind: a regular
// file, or a symlink. A non-slash output produced as a directory is NOT a
// mismatch (chromium relies on directory-valued bundles like .framework that
// are declared without a trailing slash), so it is intentionally not tested.
func TestBuild_OutputKindMismatch(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)

	tests := []struct {
		name    string
		ninja   string
		wantErr string
		skip    string
	}{
		{
			name: "DirDeclaredProducedFile",
			ninja: `build gen/: produce | ../../tools/produce.py
  out_path = gen
  kind = file

build all: phony gen/
`,
			wantErr: "declared as a directory but the command produced a non-directory",
		},
		{
			name: "DirDeclaredProducedSymlink",
			ninja: `build gen/: produce | ../../tools/produce.py
  out_path = gen
  kind = symlink
  target = some_target

build all: phony gen/
`,
			wantErr: "declared as a directory but the command produced a symlink",
			skip:    "symlink",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.skip == "symlink" && runtime.GOOS == "windows" {
				t.Skip("symlink not available on windows")
			}
			ctx := t.Context()
			dir := tempDir(t)
			setupFiles(t, dir, "TestBuild_OutputKind", nil)
			writeOutputKindNinja(t, dir, tt.ninja)

			err := runOutputKindBuild(ctx, t, dir)
			if err == nil {
				t.Fatalf("build succeeded; want failure with %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("build err = %v; want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
