// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestMissingGreenCommits(t *testing.T) {
	present := map[string]bool{"aaa": true}
	run := func(_ context.Context, _ string, args ...string) (string, error) {
		sha := args[len(args)-1] // git -C <repo> cat-file -e <sha>
		if present[sha] {
			return "", nil
		}
		return "", fmt.Errorf("not a valid object")
	}
	results := []builderResult{
		greenBuild("a", "aaa"),                               // present
		greenBuild("b", "bbb"),                               // missing
		greenBuild("c", "bbb"),                               // dup of missing
		{Builder: "d", Status: "FAILURE", SisoCommit: "ccc"}, // red, ignored
	}
	miss := missingGreenCommits(context.Background(), run, "/repo", results)
	if len(miss) != 1 || miss[0] != "bbb" {
		t.Errorf("missingGreenCommits = %v; want [bbb]", miss)
	}
}

// realVersionLog is the actual output of the "check siso version" step from a
// green linux-build-perf-siso build, used to pin the parser to reality.
const realVersionLog = `siso v1.5.19
ProdCIPD=true

CIPD package name: build/siso/linux-amd64
CIPD instance ID:  A_ml5wkFV6pKTyDSbqAd_I_2tbDeZICr6_85YreiwLYC
go	go1.26.4
mod	go.chromium.org/build/siso	(devel)
build	-buildmode=exe
build	-compiler=gc
build	-trimpath=true
CIPD URL: https://chrome-infra-packages.appspot.com/p/build/siso/linux-amd64/+/A_ml5wkFV6pKTyDSbqAd_I_2tbDeZICr6_85YreiwLYC
https://chromium.googlesource.com/build/+/e3caad25fed7e1a7300f2a1d1082550aaedd2576
failed to get siso commit in infra.git@e3caad25fed7e1a7300f2a1d1082550aaedd2576: http=429 429 Too Many Requests
`

func TestParseSisoVersionLog(t *testing.T) {
	commit, version := parseSisoVersionLog(realVersionLog)
	if commit != "e3caad25fed7e1a7300f2a1d1082550aaedd2576" {
		t.Errorf("commit = %q", commit)
	}
	if version != "v1.5.19" {
		t.Errorf("version = %q", version)
	}
}

func TestParseSisoVersionLogEmpty(t *testing.T) {
	commit, version := parseSisoVersionLog("nothing useful here")
	if commit != "" || version != "" {
		t.Errorf("got %q, %q; want empty", commit, version)
	}
}

func TestBBBuildJSON(t *testing.T) {
	line := `{"id":"8679267946044512097","number":12507,"status":"SUCCESS","input":{"gitilesCommit":{"host":"chromium.googlesource.com","project":"chromium/src","id":"d6f10a272cd644f4b6a9011bb2d30a996580e604"}},"output":{"properties":{"got_revision":"11567416b575ee01852768f4a7101cbcca80e5e6"}}}`
	var b bbBuild
	if err := json.Unmarshal([]byte(line), &b); err != nil {
		t.Fatal(err)
	}
	if b.ID != "8679267946044512097" || b.Number != 12507 || b.Status != "SUCCESS" {
		t.Errorf("got %+v", b)
	}
	// The build compiled got_revision, not the triggering gitiles commit.
	if got := b.chromiumCommit(); got != "11567416b575ee01852768f4a7101cbcca80e5e6" {
		t.Errorf("chromiumCommit = %q; want got_revision", got)
	}
}

func TestChromiumCommitFallback(t *testing.T) {
	var b bbBuild // no got_revision
	b.Input.GitilesCommit.ID = "d6f10a272cd6"
	if got := b.chromiumCommit(); got != "d6f10a272cd6" {
		t.Errorf("chromiumCommit fallback = %q; want the gitiles commit", got)
	}
}

func TestPosition(t *testing.T) {
	var b bbBuild
	b.Output.Properties.GotRevisionCp = "refs/heads/main@{#1648606}"
	if p, ok := b.position(); !ok || p != 1648606 {
		t.Errorf("position = %d, %v; want 1648606, true", p, ok)
	}
	var empty bbBuild
	if _, ok := empty.position(); ok {
		t.Error("missing got_revision_cp should be not-ok")
	}
}

func TestChromiumHealthAround(t *testing.T) {
	type cb struct {
		pos    int
		status string
	}
	mk := func(builds ...cb) cmdRunner {
		var lines []string
		for _, x := range builds {
			lines = append(lines, fmt.Sprintf(`{"status":"%s","output":{"properties":{"got_revision_cp":"refs/heads/main@{#%d}"}}}`, x.status, x.pos))
		}
		out := strings.Join(lines, "\n")
		return func(context.Context, string, ...string) (string, error) { return out, nil }
	}
	ctx := context.Background()

	// pos 145 bracketed by green builds at 130 and 160 -> chromium healthy.
	if c, _ := chromiumHealthAround(ctx, mk(cb{100, "SUCCESS"}, cb{130, "SUCCESS"}, cb{160, "SUCCESS"}), "Linux Builder", 145); c != "ok" {
		t.Errorf("bracketed green = %q; want ok", c)
	}
	// the build just after pos is red (regression landed in the batch gap).
	if c, _ := chromiumHealthAround(ctx, mk(cb{130, "SUCCESS"}, cb{160, "FAILURE"}), "Linux Builder", 145); c != "broken" {
		t.Errorf("red after = %q; want broken", c)
	}
	// the build just before pos is red (chromium already broken).
	if c, _ := chromiumHealthAround(ctx, mk(cb{130, "FAILURE"}, cb{160, "SUCCESS"}), "Linux Builder", 145); c != "broken" {
		t.Errorf("red before = %q; want broken", c)
	}
	// only builds before pos: cannot bracket, so undetermined.
	if c, _ := chromiumHealthAround(ctx, mk(cb{100, "SUCCESS"}, cb{130, "SUCCESS"}), "Linux Builder", 145); c != "unknown" {
		t.Errorf("one-sided green = %q; want unknown", c)
	}
}

func TestSisoAttributableFailures(t *testing.T) {
	results := []builderResult{
		{Builder: "green", Status: "SUCCESS"},
		{Builder: "chromium-broken", Status: "FAILURE", ChromiumCheck: "broken"}, // excused
		{Builder: "siso-broke-it", Status: "FAILURE", ChromiumCheck: "ok"},
		{Builder: "unknown", Status: "FAILURE", ChromiumCheck: "unknown"},
		{Builder: "unfetchable", Status: "ERROR"},
	}
	got := sisoAttributableFailures(results)
	want := map[string]bool{"siso-broke-it": true, "unknown": true, "unfetchable": true}
	if len(got) != len(want) {
		t.Fatalf("got %v; want keys %v", got, want)
	}
	for _, r := range got {
		if !want[r.Builder] {
			t.Errorf("unexpected attributable failure: %s", r.Builder)
		}
	}
	// The failure kind must be carried through for display.
	if d := describeFailures(got); !strings.Contains(d, "unfetchable (ERROR)") {
		t.Errorf("describeFailures missing failure kind: %q", d)
	}
}

func TestChromiumCIBuilder(t *testing.T) {
	cases := map[string]string{
		"linux-build-perf-siso":          "Linux Builder",
		"mac-build-perf-siso":            "Mac Builder",
		"win-build-perf-siso":            "Win x64 Builder",
		"win-build-perf-ci-siso":         "Win x64 Builder",
		"linux-chromeos-build-perf-siso": "linux-chromeos-rel",
		"android-build-perf-siso":        "Android arm64 Builder (dbg)",
		"ios-build-perf-siso":            "ios-simulator",
	}
	for in, want := range cases {
		if got := chromiumCIBuilder(in); got != want {
			t.Errorf("chromiumCIBuilder(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestShortSHA(t *testing.T) {
	if got := shortSHA("e3caad25fed7e1a7300f2a1d1082550aaedd2576"); got != "e3caad25fed7" {
		t.Errorf("shortSHA long = %q", got)
	}
	if got := shortSHA(""); got != "?" {
		t.Errorf("shortSHA empty = %q", got)
	}
}
