// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package rcfile

import (
	"flag"
	"testing"
)

// testGlobalFlags returns a FlagSet mimicking the global flags
// registered in main.go, for use in PreScan tests.
func testGlobalFlags() *flag.FlagSet {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.String("credential_helper", "", "")
	fs.String("cpuprofile", "", "")
	fs.String("sisorc", "", "")
	fs.Bool("nosystem_rc", false, "")
	fs.Bool("nouser_rc", false, "")
	fs.Bool("noproject_rc", false, "")
	fs.Bool("version", false, "")
	return fs
}

func TestPreScan(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want PreScanResult
	}{
		{
			name: "empty args",
			args: nil,
			want: PreScanResult{},
		},
		{
			name: "command only",
			args: []string{"ninja"},
			want: PreScanResult{CommandName: "ninja"},
		},
		{
			name: "command with flags after",
			args: []string{"ninja", "-verbose", "-C", "out/Default"},
			want: PreScanResult{
				CommandName: "ninja",
				Dir:         "out/Default",
			},
		},
		{
			name: "global flags before command",
			args: []string{"-credential_helper=gcloud", "ninja", "-verbose"},
			want: PreScanResult{CommandName: "ninja"},
		},
		{
			name: "global flag consuming value before command",
			args: []string{"-credential_helper", "gcloud", "ninja"},
			want: PreScanResult{CommandName: "ninja"},
		},
		{
			name: "sisorc with equals",
			args: []string{"--sisorc=/path/to/rc", "ninja"},
			want: PreScanResult{
				SisoRCPath:  "/path/to/rc",
				CommandName: "ninja",
			},
		},
		{
			name: "sisorc with space",
			args: []string{"--sisorc", "/path/to/rc", "ninja"},
			want: PreScanResult{
				SisoRCPath:  "/path/to/rc",
				CommandName: "ninja",
			},
		},
		{
			name: "multiple sisorc last wins",
			args: []string{"--sisorc=a.rc", "--sisorc=b.rc", "ninja"},
			want: PreScanResult{
				SisoRCPath:  "b.rc",
				CommandName: "ninja",
			},
		},
		{
			name: "nosystem_rc",
			args: []string{"--nosystem_rc", "ninja"},
			want: PreScanResult{
				NoSystemRC:  true,
				CommandName: "ninja",
			},
		},
		{
			name: "nouser_rc",
			args: []string{"--nouser_rc", "ninja"},
			want: PreScanResult{
				NoUserRC:    true,
				CommandName: "ninja",
			},
		},
		{
			name: "noproject_rc",
			args: []string{"--noproject_rc", "ninja"},
			want: PreScanResult{
				NoProjectRC: true,
				CommandName: "ninja",
			},
		},
		{
			name: "all rc control flags",
			args: []string{"--nosystem_rc", "--nouser_rc", "--noproject_rc", "--sisorc=/custom.rc", "ninja"},
			want: PreScanResult{
				SisoRCPath:  "/custom.rc",
				NoSystemRC:  true,
				NoUserRC:    true,
				NoProjectRC: true,
				CommandName: "ninja",
			},
		},
		{
			name: "C flag with equals",
			args: []string{"ninja", "-C=out/Debug"},
			want: PreScanResult{
				CommandName: "ninja",
				Dir:         "out/Debug",
			},
		},
		{
			name: "C flag with space",
			args: []string{"ninja", "-C", "out/Debug"},
			want: PreScanResult{
				CommandName: "ninja",
				Dir:         "out/Debug",
			},
		},
		{
			name: "stop at double dash",
			args: []string{"--nosystem_rc", "--", "ninja"},
			want: PreScanResult{
				NoSystemRC: true,
			},
		},
		{
			name: "complex real-world example",
			args: []string{"-credential_helper", "luci-auth", "--sisorc=/team.rc", "ninja", "-C", "out/Default", "-project=chromium", "-verbose"},
			want: PreScanResult{
				SisoRCPath:  "/team.rc",
				CommandName: "ninja",
				Dir:         "out/Default",
			},
		},
	}

	globalFlags := testGlobalFlags()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := PreScan(tt.args, globalFlags)

			if got.CommandName != tt.want.CommandName {
				t.Errorf("CommandName = %q, want %q", got.CommandName, tt.want.CommandName)
			}
			if got.Dir != tt.want.Dir {
				t.Errorf("Dir = %q, want %q", got.Dir, tt.want.Dir)
			}
			if got.NoSystemRC != tt.want.NoSystemRC {
				t.Errorf("NoSystemRC = %v, want %v", got.NoSystemRC, tt.want.NoSystemRC)
			}
			if got.NoUserRC != tt.want.NoUserRC {
				t.Errorf("NoUserRC = %v, want %v", got.NoUserRC, tt.want.NoUserRC)
			}
			if got.NoProjectRC != tt.want.NoProjectRC {
				t.Errorf("NoProjectRC = %v, want %v", got.NoProjectRC, tt.want.NoProjectRC)
			}
			if got.SisoRCPath != tt.want.SisoRCPath {
				t.Errorf("SisoRCPath = %q, want %q", got.SisoRCPath, tt.want.SisoRCPath)
			}
		})
	}
}

func TestParseFlagArg(t *testing.T) {
	tests := []struct {
		arg      string
		wantName string
		wantVal  string
		wantHas  bool
	}{
		{"-project=foo", "project", "foo", true},
		{"--verbose", "verbose", "", false},
		{"-C", "C", "", false},
		{"--sisorc=/path", "sisorc", "/path", true},
		{"-k=0", "k", "0", true},
	}
	for _, tt := range tests {
		name, value, hasValue := parseFlagArg(tt.arg)
		if name != tt.wantName || value != tt.wantVal || hasValue != tt.wantHas {
			t.Errorf("parseFlagArg(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tt.arg, name, value, hasValue, tt.wantName, tt.wantVal, tt.wantHas)
		}
	}
}
