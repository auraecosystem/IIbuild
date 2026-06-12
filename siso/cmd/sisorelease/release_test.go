// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"strings"
	"testing"
)

// fakeRunner returns recorded output keyed by the full command line, so tests
// exercise the git plumbing without spawning processes.
func fakeRunner(t *testing.T, responses map[string]string) cmdRunner {
	t.Helper()
	return func(_ context.Context, name string, args ...string) (string, error) {
		key := name + " " + strings.Join(args, " ")
		out, ok := responses[key]
		if !ok {
			t.Fatalf("unexpected command: %s", key)
		}
		return out, nil
	}
}

// rollCommitMessage must reproduce, byte for byte, the format the team ships.
// The golden text is the message of the real siso v1.5.7 roll
// (chromium-review.googlesource.com/c/chromium/src/+/7672798), minus the
// Change-Id/Reviewed-on trailers that gerrit appends on upload.
func TestRollCommitMessageGolden(t *testing.T) {
	c := candidate{
		SHA:     "87bad442ede1c60700dfabef5862c4a584621734",
		Version: "v1.5.7",
		PrevTag: "siso/v1.5.6",
		Changelog: strings.Join([]string{
			"87bad442 siso: fix race resolving intermediate directories in hashfs",
			"42b36cfe siso: parallelize HashFS initialization with config and ninja parsing",
			"a44ae99c siso: fix for stepConfig.Scandeps migration",
			"8a0460d1 test: isolate e2etests to subprocesses for parallel execution",
			"f79c16b0 siso: stepConfig.Init before writing .step_config",
			"e0857df0 roll google.golang.org/grpc from v1.79.2 to v1.79.3",
			"9e43230d siso: Introduce scandeps struct in step_config",
			"09a11e7d siso: refactor IndirectInputs as PathFilter",
			"a723c9c9 siso: update version string to v1.5.7",
		}, "\n"),
	}

	want := `siso: update to version 1.5.7

% git log --oneline \
 siso/v1.5.6..87bad442ede1c60700dfabef5862c4a584621734 siso
87bad442 siso: fix race resolving intermediate directories in hashfs
42b36cfe siso: parallelize HashFS initialization with config and ninja parsing
a44ae99c siso: fix for stepConfig.Scandeps migration
8a0460d1 test: isolate e2etests to subprocesses for parallel execution
f79c16b0 siso: stepConfig.Init before writing .step_config
e0857df0 roll google.golang.org/grpc from v1.79.2 to v1.79.3
9e43230d siso: Introduce scandeps struct in step_config
09a11e7d siso: refactor IndirectInputs as PathFilter
a723c9c9 siso: update version string to v1.5.7

Bug: 493039424
`
	if got := rollCommitMessage(c, "493039424"); got != want {
		t.Errorf("rollCommitMessage mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestRollCommitMessageBugPlaceholder(t *testing.T) {
	got := rollCommitMessage(candidate{Version: "v1.5.18", PrevTag: "siso/v1.5.17", SHA: "abc", Changelog: "abc fix"}, "")
	if !strings.HasSuffix(got, "Bug: TODO\n") {
		t.Errorf("missing TODO placeholder for empty bug:\n%s", got)
	}
	if !strings.HasPrefix(got, "siso: update to version 1.5.18\n") {
		t.Errorf("title strips the v prefix:\n%s", got)
	}
}

func TestNextPatchVersion(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		wantErr  bool
	}{
		{in: "v1.5.18", want: "v1.5.19"},
		{in: "v1.5.9", want: "v1.5.10"},
		{in: "1.5.18", want: "v1.5.19"}, // tolerate a missing leading v
		{in: "v1.5", wantErr: true},
		{in: "v1.5.x", wantErr: true},
	} {
		got, err := nextPatchVersion(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("nextPatchVersion(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("nextPatchVersion(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{a: "v1.5.18", b: "v1.5.17", want: 1},
		{a: "v1.5.14", b: "v1.5.17", want: -1}, // candidate behind main
		{a: "v1.5.17", b: "v1.5.17", want: 0},
		{a: "v1.6.0", b: "v1.5.99", want: 1},
		{a: "v2.0.0", b: "v1.9.9", want: 1},
	} {
		got, err := compareVersions(tc.a, tc.b)
		if err != nil || got != tc.want {
			t.Errorf("compareVersions(%q, %q) = %d, %v; want %d", tc.a, tc.b, got, err, tc.want)
		}
	}
}

func TestReadVersionID(t *testing.T) {
	mainGo := `package main

var (
	traceFile string
)

const versionID = "v1.5.18"
const versionStr = "siso " + versionID

func main() {}
`
	run := fakeRunner(t, map[string]string{
		"git -C /repo show deadbeef:siso/main.go": mainGo,
	})
	got, err := readVersionID(context.Background(), run, "/repo", "deadbeef")
	if err != nil || got != "v1.5.18" {
		t.Fatalf("readVersionID = %q, %v; want v1.5.18", got, err)
	}
}

func TestLatestReleaseTag(t *testing.T) {
	run := fakeRunner(t, map[string]string{
		"git -C /repo tag --list siso/v* --sort=-version:refname": "siso/v1.5.20\nsiso/v1.5.19\nsiso/v1.5.18\n",
	})
	// Candidate v1.5.20: its own tag (e.g. a local in-progress one from a
	// failed push) must be skipped, so the previous release is v1.5.19.
	got, err := latestReleaseTag(context.Background(), run, "/repo", "v1.5.20")
	if err != nil || got != "siso/v1.5.19" {
		t.Fatalf("latestReleaseTag = %q, %v; want siso/v1.5.19", got, err)
	}
	// When the candidate's tag does not exist yet, the newest tag is returned.
	got, err = latestReleaseTag(context.Background(), run, "/repo", "v1.5.21")
	if err != nil || got != "siso/v1.5.20" {
		t.Fatalf("latestReleaseTag = %q, %v; want siso/v1.5.20", got, err)
	}
}

func TestChangelogTrimsTrailingNewline(t *testing.T) {
	run := fakeRunner(t, map[string]string{
		"git -C /repo log --oneline siso/v1.5.17..deadbeef -- :(top)siso": "abc one\ndef two\n",
	})
	got, err := changelog(context.Background(), run, "/repo", "siso/v1.5.17", "deadbeef")
	if err != nil {
		t.Fatal(err)
	}
	if want := "abc one\ndef two"; got != want {
		t.Errorf("changelog = %q; want %q", got, want)
	}
}
