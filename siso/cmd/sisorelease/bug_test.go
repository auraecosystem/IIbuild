// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"bytes"
	"net/url"
	"strings"
	"testing"
)

func TestPrintReleaseBugSteps(t *testing.T) {
	var buf bytes.Buffer
	c := candidate{
		SHA:       "87bad442ede1c60700dfabef5862c4a584621734",
		Version:   "v1.5.20",
		PrevTag:   "siso/v1.5.19",
		Changelog: "abc1234 siso: a fix",
	}
	printReleaseBugSteps(&buf, c, "490923043", "1363614")
	s := buf.String()

	// the release-info comment goes on THIS release's existing bug.
	for _, want := range []string{"b/490923043", "candidate 87bad442", "abc1234 siso: a fix"} {
		if !strings.Contains(s, want) {
			t.Errorf("release-info comment missing %q:\n%s", want, s)
		}
	}
	// it creates the NEXT release's bug, titled Rollout v1.5.21, whose
	// description chains back to this release and links the runbook.
	for _, want := range []string{
		"Rollout v1.5.21",
		"previous b/490923043 Rollout v1.5.20",
		"Steps: go/siso-development?#roll-out-process",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("next-bug step missing %q:\n%s", want, s)
		}
	}
	// the forward chain is added back to this bug.
	if !strings.Contains(s, "next b/<the new bug id>") {
		t.Errorf("forward chain missing:\n%s", s)
	}
}

func TestPrintReleaseBugStepsNoBug(t *testing.T) {
	var buf bytes.Buffer
	c := candidate{SHA: "abc", Version: "v1.5.20", PrevTag: "siso/v1.5.19", Changelog: "x"}
	printReleaseBugSteps(&buf, c, "", "1363614")
	if !strings.Contains(buf.String(), "this release's bug") {
		t.Errorf("with no -bug it should reference the current bug generically:\n%s", buf.String())
	}
}

func TestNewIssueURL(t *testing.T) {
	u, err := url.Parse(newIssueURL("1363614", "Rollout v1.5.21", ""))
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "issuetracker.google.com" || u.Path != "/issues/new" {
		t.Fatalf("unexpected target: %s://%s%s", u.Scheme, u.Host, u.Path)
	}
	q := u.Query()
	if q.Get("component") != "1363614" || q.Get("title") != "Rollout v1.5.21" {
		t.Errorf("query = %v", q)
	}
	if q.Has("description") {
		t.Errorf("empty description should be omitted: %v", q)
	}
}

func TestNewIssueURLOmitsEmptyComponent(t *testing.T) {
	u, err := url.Parse(newIssueURL("", "t", "d"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Has("component") {
		t.Errorf("empty component should be omitted: %s", u)
	}
}
