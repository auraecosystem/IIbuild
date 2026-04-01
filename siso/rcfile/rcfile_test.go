// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package rcfile

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    []Entry
		wantErr bool
	}{
		{
			name:    "empty file",
			content: "",
			want:    nil,
		},
		{
			name:    "comments and blank lines",
			content: "# comment\n\n  # indented comment\n",
			want:    nil,
		},
		{
			name:    "startup qualifier",
			content: "startup -credential_helper=luci-auth\n",
			want: []Entry{
				{Qualifier: "startup", Args: []string{"-credential_helper=luci-auth"}, Line: 1},
			},
		},
		{
			name:    "common qualifier",
			content: "common -project=my-project\n",
			want: []Entry{
				{Qualifier: "common", Args: []string{"-project=my-project"}, Line: 1},
			},
		},
		{
			name:    "command qualifier with multiple flags",
			content: "ninja -verbose -local_jobs=8 -k=0\n",
			want: []Entry{
				{Qualifier: "ninja", Args: []string{"-verbose", "-local_jobs=8", "-k=0"}, Line: 1},
			},
		},
		{
			name: "multiple lines",
			content: `startup -credential_helper=gcloud
common -project=foo
ninja -verbose
recall -project=bar
`,
			want: []Entry{
				{Qualifier: "startup", Args: []string{"-credential_helper=gcloud"}, Line: 1},
				{Qualifier: "common", Args: []string{"-project=foo"}, Line: 2},
				{Qualifier: "ninja", Args: []string{"-verbose"}, Line: 3},
				{Qualifier: "recall", Args: []string{"-project=bar"}, Line: 4},
			},
		},
		{
			name:    "line continuation",
			content: "ninja \\\n  -verbose \\\n  -local_jobs=8\n",
			want: []Entry{
				{Qualifier: "ninja", Args: []string{"-verbose", "-local_jobs=8"}, Line: 3},
			},
		},
		{
			name:    "inline comment",
			content: "ninja -verbose # enable verbose output\n",
			want: []Entry{
				{Qualifier: "ninja", Args: []string{"-verbose"}, Line: 1},
			},
		},
		{
			name:    "hash in flag value",
			content: "ninja -flag=val#2\n",
			want: []Entry{
				{Qualifier: "ninja", Args: []string{"-flag=val#2"}, Line: 1},
			},
		},
		{
			name:    "qualifier without flags",
			content: "ninja\n",
			wantErr: true,
		},
		{
			name:    "unterminated continuation",
			content: "ninja -verbose \\\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".sisorc")
			if err := os.WriteFile(path, []byte(tt.content), 0644); err != nil {
				t.Fatal(err)
			}

			got, err := ParseFile(path)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if len(got) != len(tt.want) {
				t.Fatalf("got %d entries, want %d", len(got), len(tt.want))
			}
			for i := range got {
				if got[i].Qualifier != tt.want[i].Qualifier {
					t.Errorf("entry %d: qualifier = %q, want %q", i, got[i].Qualifier, tt.want[i].Qualifier)
				}
				if got[i].Line != tt.want[i].Line {
					t.Errorf("entry %d: line = %d, want %d", i, got[i].Line, tt.want[i].Line)
				}
				if got[i].File != path {
					t.Errorf("entry %d: file = %q, want %q", i, got[i].File, path)
				}
				if len(got[i].Args) != len(tt.want[i].Args) {
					t.Errorf("entry %d: got %d args, want %d", i, len(got[i].Args), len(tt.want[i].Args))
					continue
				}
				for j := range got[i].Args {
					if got[i].Args[j] != tt.want[i].Args[j] {
						t.Errorf("entry %d arg %d = %q, want %q", i, j, got[i].Args[j], tt.want[i].Args[j])
					}
				}
			}
		})
	}
}

func TestParseFile_NotFound(t *testing.T) {
	_, err := ParseFile("/nonexistent/.sisorc")
	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
}

func TestStartupArgs(t *testing.T) {
	cfg := NewConfig([]Entry{
		{Qualifier: "startup", Args: []string{"-credential_helper=gcloud"}},
		{Qualifier: "common", Args: []string{"-project=foo"}},
		{Qualifier: "startup", Args: []string{"-cpuprofile=out.prof"}},
		{Qualifier: "ninja", Args: []string{"-verbose"}},
	})

	if got, want := cfg.StartupArgs(), []string{"-credential_helper=gcloud", "-cpuprofile=out.prof"}; !slices.Equal(got, want) {
		t.Errorf("StartupArgs() = %v, want %v", got, want)
	}
}

func TestStartupArgs_NilConfig(t *testing.T) {
	var cfg *Config
	if got := cfg.StartupArgs(); got != nil {
		t.Errorf("StartupArgs() on nil config = %v, want nil", got)
	}
}

func TestCommandArgs(t *testing.T) {
	cfg := NewConfig([]Entry{
		{Qualifier: "startup", Args: []string{"-credential_helper=gcloud"}},
		{Qualifier: "common", Args: []string{"-project=foo", "-verbose"}},
		{Qualifier: "ninja", Args: []string{"-local_jobs=8"}},
		{Qualifier: "recall", Args: []string{"-project=bar"}},
	})

	// Create a FlagSet that recognizes -project and -verbose and -local_jobs.
	ninjaFS := flag.NewFlagSet("ninja", flag.ContinueOnError)
	ninjaFS.String("project", "", "")
	ninjaFS.Bool("verbose", false, "")
	ninjaFS.Int("local_jobs", 0, "")

	got, err := cfg.CommandArgs("ninja", ninjaFS)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := got, []string{"-project=foo", "-verbose", "-local_jobs=8"}; !slices.Equal(got, want) {
		t.Errorf("CommandArgs(ninja) = %v, want %v", got, want)
	}
}

func TestCommandArgs_CommonFiltering(t *testing.T) {
	cfg := NewConfig([]Entry{
		{Qualifier: "common", Args: []string{"-project=foo", "-verbose", "-local_jobs=8"}},
	})

	// FlagSet that only knows -project.
	fs := flag.NewFlagSet("recall", flag.ContinueOnError)
	fs.String("project", "", "")

	got, err := cfg.CommandArgs("recall", fs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := got, []string{"-project=foo"}; !slices.Equal(got, want) {
		t.Errorf("CommandArgs(recall) = %v, want %v", got, want)
	}
}

func TestCommandArgs_NilConfig(t *testing.T) {
	var cfg *Config
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	got, err := cfg.CommandArgs("ninja", fs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Errorf("CommandArgs on nil config = %v, want nil", got)
	}
}

func TestCommandArgs_Ordering(t *testing.T) {
	// Entries from multiple files — later files override earlier.
	cfg := NewConfig([]Entry{
		{Qualifier: "common", Args: []string{"-project=system"}, File: "/etc/sisorc"},
		{Qualifier: "ninja", Args: []string{"-local_jobs=4"}, File: "/etc/sisorc"},
		{Qualifier: "common", Args: []string{"-project=user"}, File: "~/.sisorc"},
		{Qualifier: "ninja", Args: []string{"-local_jobs=16"}, File: "~/.sisorc"},
	})

	fs := flag.NewFlagSet("ninja", flag.ContinueOnError)
	fs.String("project", "", "")
	fs.Int("local_jobs", 0, "")

	got, err := cfg.CommandArgs("ninja", fs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// All args preserved in order; Go's flag.Parse uses last-wins.
	if got, want := got, []string{"-project=system", "-local_jobs=4", "-project=user", "-local_jobs=16"}; !slices.Equal(got, want) {
		t.Errorf("CommandArgs(ninja) = %v, want %v", got, want)
	}
}

func TestCommandArgs_UnknownCommandFlag(t *testing.T) {
	cfg := NewConfig([]Entry{
		{Qualifier: "ninja", Args: []string{"-nonexistent=foo"}, File: "/home/user/.sisorc", Line: 5},
	})

	fs := flag.NewFlagSet("ninja", flag.ContinueOnError)
	fs.String("project", "", "")

	_, err := cfg.CommandArgs("ninja", fs)
	if err == nil {
		t.Fatal("expected error for unknown command-specific flag")
	}
	// Error should mention the file, line number, flag name, and command.
	errMsg := err.Error()
	for _, want := range []string{"/home/user/.sisorc", "5", "nonexistent", "ninja"} {
		if !strings.Contains(errMsg, want) {
			t.Errorf("error %q should contain %q", errMsg, want)
		}
	}
}

func TestCommandArgs_UnknownCommonFlagSilentlySkipped(t *testing.T) {
	cfg := NewConfig([]Entry{
		{Qualifier: "common", Args: []string{"-project=foo", "-nonexistent=bar"}},
	})

	fs := flag.NewFlagSet("ninja", flag.ContinueOnError)
	fs.String("project", "", "")

	got, err := cfg.CommandArgs("ninja", fs)
	if err != nil {
		t.Fatalf("common unknown flags should be silently skipped, got error: %v", err)
	}
	if got, want := got, []string{"-project=foo"}; !slices.Equal(got, want) {
		t.Errorf("CommandArgs(ninja) = %v, want %v", got, want)
	}
}

func TestCommandArgs_InvalidFlagFormat(t *testing.T) {
	cfg := NewConfig([]Entry{
		{Qualifier: "ninja", Args: []string{"not-a-flag"}, File: "/home/user/.sisorc", Line: 3},
	})

	fs := flag.NewFlagSet("ninja", flag.ContinueOnError)
	fs.String("project", "", "")

	_, err := cfg.CommandArgs("ninja", fs)
	if err == nil {
		t.Fatal("expected error for non-flag argument in command section")
	}
	errMsg := err.Error()
	for _, want := range []string{"/home/user/.sisorc", "3", "not-a-flag", "ninja"} {
		if !strings.Contains(errMsg, want) {
			t.Errorf("error %q should contain %q", errMsg, want)
		}
	}
}

func TestExtractFlagName(t *testing.T) {
	tests := []struct {
		arg  string
		want string
	}{
		{"-project=foo", "project"},
		{"--verbose", "verbose"},
		{"-C", "C"},
		{"--local_jobs=8", "local_jobs"},
		{"not-a-flag", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := extractFlagName(tt.arg); got != tt.want {
			t.Errorf("extractFlagName(%q) = %q, want %q", tt.arg, got, tt.want)
		}
	}
}
