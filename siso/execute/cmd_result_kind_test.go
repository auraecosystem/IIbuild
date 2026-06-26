// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execute

import (
	"strings"
	"testing"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
)

// TestCheckResultOutputKinds verifies the remote/cache-path kind check: a
// declared directory output (a trailing-slash target, held in OutputDirs) must
// come back from the action result as a directory, not a file or symlink. This
// is the counterpart to the local Lstat check in (*Builder).checkDirOutputKinds
// and catches a kind flip even when the output is not materialized locally.
func TestCheckResultOutputKinds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		result  *rpb.ActionResult
		wantErr string
	}{
		{
			name: "dir output produced as directory",
			result: &rpb.ActionResult{
				OutputDirectories: []*rpb.OutputDirectory{{Path: "gendir"}},
			},
			wantErr: "",
		},
		{
			name: "dir output produced as file",
			result: &rpb.ActionResult{
				OutputFiles: []*rpb.OutputFile{{Path: "gendir"}},
			},
			wantErr: "produced a file",
		},
		{
			name: "dir output produced as symlink",
			result: &rpb.ActionResult{
				OutputSymlinks: []*rpb.OutputSymlink{{Path: "gendir", Target: "elsewhere"}},
			},
			wantErr: "produced a symlink",
		},
		{
			name: "sibling file output alongside the directory is fine",
			result: &rpb.ActionResult{
				OutputFiles:       []*rpb.OutputFile{{Path: "gen.o"}},
				OutputDirectories: []*rpb.OutputDirectory{{Path: "gendir"}},
			},
			wantErr: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Cmd{
				WorkDir:    "out/Default",
				OutputDirs: []string{"out/Default/gendir"},
			}
			c.SetActionResult(tc.result, false)
			err := c.checkResultOutputKinds()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Errorf("checkResultOutputKinds() = %v; want nil", err)
			case tc.wantErr != "" && err == nil:
				t.Errorf("checkResultOutputKinds() = nil; want error containing %q", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Errorf("checkResultOutputKinds() = %v; want it to contain %q", err, tc.wantErr)
			}
		})
	}
}
