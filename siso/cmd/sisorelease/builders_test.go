// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	line := `{"id":"8679267946044512097","number":12507,"status":"SUCCESS","input":{"gitilesCommit":{"host":"chromium.googlesource.com","project":"chromium/src","id":"d6f10a272cd644f4b6a9011bb2d30a996580e604"}}}`
	var b bbBuild
	if err := json.Unmarshal([]byte(line), &b); err != nil {
		t.Fatal(err)
	}
	if b.ID != "8679267946044512097" || b.Number != 12507 || b.Status != "SUCCESS" {
		t.Errorf("got %+v", b)
	}
	if b.Input.GitilesCommit.ID != "d6f10a272cd644f4b6a9011bb2d30a996580e604" {
		t.Errorf("chromium commit = %q", b.Input.GitilesCommit.ID)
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
	for _, b := range got {
		if !want[b] {
			t.Errorf("unexpected attributable failure: %s", b)
		}
	}
}

func TestChromiumCIBuilder(t *testing.T) {
	cases := map[string]string{
		"linux-build-perf-siso":          "Linux Builder",
		"mac-build-perf-siso":            "Mac Builder",
		"win-build-perf-siso":            "Win x64 Builder",
		"win-build-perf-ci-siso":         "Win x64 Builder",
		"linux-chromeos-build-perf-siso": "linux-chromeos-rel",
		"ios-build-perf-siso":            "", // unmapped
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
