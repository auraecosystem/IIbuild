// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"bytes"
	"strings"
	"testing"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/reapitest"
)

func TestBuild_Auxiliary_Remote(t *testing.T) {
	ctx := t.Context()
	testDataName := t.Name()

	cases := []struct {
		name     string
		exitCode int32
		wantErr  bool
	}{
		{
			name:     "success",
			exitCode: 0,
			wantErr:  false,
		},
		{
			// We expect auxiliary output paths digest to be recorded regardless of execution success or failure.
			name:     "failure",
			exitCode: 1,
			wantErr:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := tempDir(t)
			runNinjaTest := func(t *testing.T, refake *reapitest.Fake, outputLog *bytes.Buffer) (build.Stats, error) {
				t.Helper()
				var ds build.DataSource
				defer func() {
					err := ds.Close(ctx)
					if err != nil {
						t.Error(err)
					}
				}()
				ds.Client = reapitest.New(ctx, t, refake)
				opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
					StateFile:  ".siso_fs_state",
					DataSource: ds,
				})
				defer cleanup()
				opt.REExecEnable = true
				opt.StrictRemote = true
				opt.REAPIClient = ds.Client
				opt.OutputLogWriter = outputLog
				stats, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
				return stats, err
			}

			setupFiles(t, dir, testDataName, nil)

			outContent := []byte("out-content")
			outDigest := digest.FromBytes("", outContent)
			auxContent := []byte("aux-content")
			auxDigest := digest.FromBytes("", auxContent)

			auxDirFileContent := []byte("aux-dir-file-content")
			auxTree := &rpb.Tree{Root: &rpb.Directory{
				Files: []*rpb.FileNode{{
					Name:   "file",
					Digest: digest.FromBytes("", auxDirFileContent).Digest().Proto(),
				}},
			}}
			auxTreeBytes, marshalErr := proto.Marshal(auxTree)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			auxTreeDigest := digest.FromBytes("", auxTreeBytes)

			fakere := &reapitest.Fake{
				ExecuteFunc: func(re *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
					re.Put(ctx, auxContent)
					re.Put(ctx, outContent)
					re.Put(ctx, auxDirFileContent)
					re.Put(ctx, auxTreeBytes)
					return &rpb.ActionResult{
						ExitCode: tc.exitCode,
						OutputFiles: []*rpb.OutputFile{
							{
								Path:   "out.o",
								Digest: outDigest.Digest().Proto(),
							},
							{
								Path:   "../aux.out",
								Digest: auxDigest.Digest().Proto(),
							},
						},
						OutputDirectories: []*rpb.OutputDirectory{
							{
								Path:       "../aux_dir",
								TreeDigest: auxTreeDigest.Digest().Proto(),
							},
						},
					}, nil
				},
			}

			var outputLog bytes.Buffer
			stats, err := runNinjaTest(t, fakere, &outputLog)
			if tc.wantErr {
				if err == nil {
					t.Errorf("ninja nil err; want error")
				}
			} else {
				if err != nil {
					t.Errorf("ninja %v; want nil err", err)
				}
			}
			if stats.Remote != 1 {
				t.Errorf("stats.Remote=%d; want 1", stats.Remote)
			}

			logs := make(map[string]string)

			logStr := outputLog.String()
			lines := strings.Split(logStr, "\n")
			var parsingAux bool
			for _, line := range lines {
				if line == "auxiliary outputs:" {
					parsingAux = true
					continue
				}
				if parsingAux {
					parts := strings.SplitN(line, "=", 2)
					if len(parts) == 2 {
						logs[parts[0]] = parts[1]
					}
				}
			}

			checkLog := func(name string, wantDigest string) {
				t.Helper()
				digest, ok := logs[name]
				if !ok {
					t.Errorf("auxiliary_output %s not found in logs\nLogs:\n%v", name, logs)
					return
				}
				if digest != wantDigest {
					t.Errorf("auxiliary_output %s digest=%s; want %s", name, digest, wantDigest)
				}
			}

			checkLogNotPresent := func(name string) {
				t.Helper()
				if _, ok := logs[name]; ok {
					t.Errorf("auxiliary_output %s found in logs; want it to be absent", name)
				}
			}

			checkLog("out/aux.out", auxDigest.Digest().String())
			checkLog("out/aux_dir/", auxTreeDigest.Digest().String())
			checkLogNotPresent("out/aux_dir/file")
			checkLogNotPresent("out/aux_missing.out")
			checkLogNotPresent("out/aux_missing_dir")
		})
	}
}
