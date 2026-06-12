// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// depsRunner fakes the two git calls depsAtOriginMain makes: rev-parse
// --show-prefix (repo root) and show origin/main:<path> (the DEPS content).
func depsRunner(t *testing.T, content string, showErr bool) cmdRunner {
	t.Helper()
	return func(_ context.Context, _ string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "rev-parse --show-prefix"):
			return "", nil // DEPS at repo root
		case strings.Contains(joined, "show origin/main:"):
			if showErr {
				return "", fmt.Errorf("path does not exist")
			}
			return content, nil
		}
		t.Fatalf("unexpected command: git %s", joined)
		return "", nil
	}
}

const depsSnippet = `vars = {
  # siso CIPD package version.
  'siso_version': 'git_revision:c7dcf419b19a4a7377fa8e3e3f5fad5dffe10cf2',

  'reclient_version': 're_client_version:0.150.0',
}
`

func TestRewriteSisoVersion(t *testing.T) {
	const newSHA = "87bad442ede1c60700dfabef5862c4a584621734"
	got, n := rewriteSisoVersion(depsSnippet, newSHA)
	if n != 1 {
		t.Fatalf("changed %d siso_version vars, want 1", n)
	}
	if !strings.Contains(got, "'git_revision:"+newSHA+"'") {
		t.Errorf("new sha not present:\n%s", got)
	}
	if strings.Contains(got, "c7dcf419") {
		t.Errorf("old sha still present:\n%s", got)
	}
	// The reclient_version var must be untouched.
	if !strings.Contains(got, "'re_client_version:0.150.0'") {
		t.Errorf("rewrote an unrelated var:\n%s", got)
	}
}

func TestRewriteSisoVersionCounts(t *testing.T) {
	if _, n := rewriteSisoVersion("no var here", "deadbeef"); n != 0 {
		t.Errorf("count = %d, want 0 when absent", n)
	}
	two := depsSnippet + "\n  'siso_version': 'git_revision:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',\n"
	if _, n := rewriteSisoVersion(two, "deadbeef"); n != 2 {
		t.Errorf("count = %d, want 2 when duplicated", n)
	}
}

func TestRollPlan(t *testing.T) {
	const newSHA = "87bad442ede1c60700dfabef5862c4a584621734"
	tgt := rollTarget{Name: "chromium", DEPS: "/c/src/DEPS"}
	oldVar, newVar, err := rollPlan(context.Background(), depsRunner(t, depsSnippet, false), tgt, newSHA)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(oldVar, "c7dcf419") {
		t.Errorf("oldVar = %q", oldVar)
	}
	if newVar != "'siso_version': 'git_revision:"+newSHA+"'" {
		t.Errorf("newVar = %q", newVar)
	}
}

func TestRollPlanErrors(t *testing.T) {
	tgt := rollTarget{DEPS: "/c/src/DEPS"}
	// origin/main DEPS unreadable.
	if _, _, err := rollPlan(context.Background(), depsRunner(t, "", true), tgt, "deadbeef"); err == nil {
		t.Error("unreadable origin/main DEPS should error")
	}
	// DEPS present but no siso_version var.
	if _, _, err := rollPlan(context.Background(), depsRunner(t, "vars = {}\n", false), tgt, "deadbeef"); err == nil {
		t.Error("DEPS without siso_version should error")
	}
}

func TestDepsPath(t *testing.T) {
	if got := depsPath("/c/src"); got != "/c/src/DEPS" {
		t.Errorf("depsPath(dir) = %q", got)
	}
	if got := depsPath("/c/src/DEPS"); got != "/c/src/DEPS" {
		t.Errorf("depsPath(file) = %q", got)
	}
}

func TestAndroidProjectDir(t *testing.T) {
	if got := androidProjectDir("/aosp"); got != "/aosp/prebuilts/siso" {
		t.Errorf("from AOSP root = %q", got)
	}
	if got := androidProjectDir("/aosp/prebuilts/siso"); got != "/aosp/prebuilts/siso" {
		t.Errorf("from prebuilts/siso path should be unchanged = %q", got)
	}
}

func TestRollBranch(t *testing.T) {
	if got := rollBranch("v1.5.18"); got != "siso-roll-1.5.18" {
		t.Errorf("rollBranch = %q", got)
	}
}

func TestRevFromVar(t *testing.T) {
	got := revFromVar("'siso_version': 'git_revision:87bad442ede1c60700dfabef5862c4a584621734'")
	if got != "87bad442ede1c60700dfabef5862c4a584621734" {
		t.Errorf("revFromVar = %q", got)
	}
	if revFromVar("no revision here") != "" {
		t.Error("revFromVar should be empty when absent")
	}
}
