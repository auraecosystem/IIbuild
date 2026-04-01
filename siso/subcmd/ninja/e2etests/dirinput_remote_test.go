// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/reapitest"
)

func TestBuild_DirInput_Remote(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}

	tests := []struct {
		name       string
		unzipRemote bool
		mkzipRemote bool
	}{
		{name: "AllRemote", unzipRemote: true, mkzipRemote: true},
		{name: "RemoteUnzip", unzipRemote: true, mkzipRemote: false},
		{name: "RemoteMkzip", unzipRemote: false, mkzipRemote: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testDirInputRemote(t, tt.unzipRemote, tt.mkzipRemote)
		})
	}
}

func testDirInputRemote(t *testing.T, unzipRemote, mkzipRemote bool) {
	ctx := t.Context()
	dir := tempDir(t)

	// File contents for fake remote execution.
	helloContent := []byte("Hello, world!\n")
	nestedContent := []byte("Nested file\n")
	repackagedContent := []byte("repackaged zip content\n")

	fakere := &reapitest.Fake{
		ExecuteFunc: func(re *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			var cmd rpb.Command
			err := re.FetchProto(ctx, action.CommandDigest, &cmd)
			if err != nil {
				return nil, fmt.Errorf("fetch command: %w", err)
			}

			// Detect which step by checking output paths.
			hasOutputDir := len(cmd.OutputDirectories) > 0 || hasDirInOutputPaths(cmd.OutputPaths) //nolint:staticcheck

			if hasOutputDir {
				// unzip step: produce directory output.
				helloDg, err := re.Put(ctx, helloContent)
				if err != nil {
					return nil, err
				}
				nestedDg, err := re.Put(ctx, nestedContent)
				if err != nil {
					return nil, err
				}

				// Build a Tree proto for the extracted directory.
				subdir := &rpb.Directory{
					Files: []*rpb.FileNode{
						{Name: "nested.txt", Digest: nestedDg},
					},
				}
				subdirBytes, err := proto.Marshal(subdir)
				if err != nil {
					return nil, err
				}
				subdirDg, err := re.Put(ctx, subdirBytes)
				if err != nil {
					return nil, err
				}

				root := &rpb.Directory{
					Files: []*rpb.FileNode{
						{Name: "hello.txt", Digest: helloDg},
					},
					Directories: []*rpb.DirectoryNode{
						{Name: "subdir", Digest: subdirDg},
					},
				}

				tree := &rpb.Tree{
					Root:     root,
					Children: []*rpb.Directory{subdir},
				}
				treeBytes, err := proto.Marshal(tree)
				if err != nil {
					return nil, err
				}
				treeDg, err := re.Put(ctx, treeBytes)
				if err != nil {
					return nil, err
				}

				return &rpb.ActionResult{
					ExitCode: 0,
					OutputDirectories: []*rpb.OutputDirectory{
						{
							Path:       "obj/extracted",
							TreeDigest: treeDg,
						},
					},
				}, nil
			}

			// mkzip step: produce file output.
			outDg, err := re.Put(ctx, repackagedContent)
			if err != nil {
				return nil, err
			}
			return &rpb.ActionResult{
				ExitCode: 0,
				OutputFiles: []*rpb.OutputFile{
					{
						Path:   "obj/repackaged.zip",
						Digest: outDg,
					},
				},
			}, nil
		},
	}

	var ds build.DataSource
	defer func() {
		err := ds.Close(ctx)
		if err != nil {
			t.Error(err)
		}
	}()
	ds.Client = reapitest.New(ctx, t, fakere)
	ds.Cache = ds.Client.CacheStore()

	// Write star config based on which steps are remote.
	starConfig := generateStarConfig(unzipRemote, mkzipRemote)
	starPath := filepath.Join(dir, "build/config/siso/main.star")

	runNinja := func(t *testing.T) (build.Stats, error) {
		t.Helper()
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
			StateFile:   ".siso_fs_state",
			DataSource:  ds,
			OutputLocal: func(context.Context, string) bool { return true },
		})
		defer cleanup()
		opt.REAPIClient = ds.Client
		opt.OutputLocal = func(context.Context, string) bool { return true }
		return ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	}

	setupFiles(t, dir, "TestBuild_DirInput_Remote", nil)
	if err := os.WriteFile(starPath, []byte(starConfig), 0644); err != nil {
		t.Fatalf("write star config: %v", err)
	}

	t.Logf("-- first build (unzipRemote=%v, mkzipRemote=%v)", unzipRemote, mkzipRemote)
	stats, err := runNinja(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	t.Logf("first build stats: done=%d skipped=%d remote=%d local=%d", stats.Done, stats.Skipped, stats.Remote, stats.Local)

	wantRemote := 0
	if unzipRemote {
		wantRemote++
	}
	if mkzipRemote {
		wantRemote++
	}
	if stats.Remote != wantRemote {
		t.Errorf("remote=%d; want %d", stats.Remote, wantRemote)
	}

	// Verify extracted file contents on disk.
	wantFiles := map[string][]byte{
		"out/siso/obj/extracted/hello.txt":          helloContent,
		"out/siso/obj/extracted/subdir/nested.txt":  nestedContent,
	}
	for fname, want := range wantFiles {
		buf, err := os.ReadFile(filepath.Join(dir, fname))
		if err != nil {
			t.Errorf("readfile(%q): %v", fname, err)
			continue
		}
		if string(buf) != string(want) {
			t.Errorf("%s content=%q; want=%q", fname, buf, want)
		}
	}

	// Verify repackaged output exists.
	_, err = os.ReadFile(filepath.Join(dir, "out/siso/obj/repackaged.zip"))
	if err != nil {
		t.Errorf("readfile repackaged.zip: %v", err)
	}

	t.Logf("-- confirm no-op")
	stats, err = runNinja(t)
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Skipped != stats.Total {
		t.Errorf("expected all steps skipped, got skipped=%d total=%d", stats.Skipped, stats.Total)
	}
}

func generateStarConfig(unzipRemote, mkzipRemote bool) string {
	unzipRule := `            {
                "name": "unzip",
                "action": "unzip",`
	if unzipRemote {
		unzipRule += `
                "remote": True,
                "platform_ref": "default",`
	}
	unzipRule += `
            }`

	mkzipRule := `            {
                "name": "mkzip",
                "action": "mkzip",`
	if mkzipRemote {
		mkzipRule += `
                "remote": True,
                "platform_ref": "default",`
	}
	mkzipRule += `
            }`

	config := `load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    step_config = {
        "platforms": {
            "default": {
                "OSFamily": "Linux",
            },
        },
        "rules": [
` + unzipRule + `,
` + mkzipRule + `,
        ],
    }
    return module(
        "config",
        step_config = json.encode(step_config),
        filegroups = {},
        handlers = {},
    )
`
	return config
}

// hasDirInOutputPaths checks if any OutputPaths entry looks like a directory.
// In newer REAPI versions, OutputPaths is used instead of OutputDirectories.
func hasDirInOutputPaths(paths []string) bool {
	for _, p := range paths {
		if p == "obj/extracted" {
			return true
		}
	}
	return false
}
