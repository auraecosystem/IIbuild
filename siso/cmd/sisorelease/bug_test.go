// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"
)

func TestPreviousReleaseBug(t *testing.T) {
	body := "% git log --oneline \\\n siso/v1.5.5..abc siso\nabc siso: a fix\n\nBug: 490923043\n"
	run := func(context.Context, string, ...string) (string, error) { return body, nil }
	if got := previousReleaseBug(context.Background(), run, "/chromium", "1.5.6"); got != "490923043" {
		t.Errorf("previousReleaseBug = %q; want 490923043", got)
	}

	runNone := func(context.Context, string, ...string) (string, error) { return "no trailer here", nil }
	if got := previousReleaseBug(context.Background(), runNone, "/chromium", "1.5.6"); got != "" {
		t.Errorf("previousReleaseBug = %q; want empty", got)
	}
}

func TestManualBugFilerChainNamesPrevBug(t *testing.T) {
	var buf bytes.Buffer
	f := manualBugFiler{out: &buf}
	if _, err := f.File(context.Background(), bugContent{Title: "Rollout v1.5.20", Description: "d\n", PrevBug: "490923043"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "b/490923043") {
		t.Errorf("chain note should name the previous bug:\n%s", buf.String())
	}
}

func TestReleaseBug(t *testing.T) {
	c := candidate{
		SHA:       "87bad442ede1c60700dfabef5862c4a584621734",
		Version:   "v1.5.18",
		PrevTag:   "siso/v1.5.17",
		Changelog: "abc1234 siso: fix one\ndef5678 siso: fix two",
	}
	b := releaseBug(c, "1363614")

	if b.Title != "Rollout v1.5.18" {
		t.Errorf("Title = %q; want Rollout v1.5.18", b.Title)
	}
	if b.Component != "1363614" {
		t.Errorf("Component = %q", b.Component)
	}
	// Description: "candidate <sha>" then the same git-log block the roll commit
	// carries, in a code fence.
	if !strings.HasPrefix(b.Description, "candidate "+c.SHA+"\n") {
		t.Errorf("description should lead with the candidate sha:\n%s", b.Description)
	}
	for _, want := range []string{"```", "% git log --oneline", "siso/v1.5.17..87bad442", "abc1234 siso: fix one", "def5678 siso: fix two"} {
		if !strings.Contains(b.Description, want) {
			t.Errorf("Description missing %q:\n%s", want, b.Description)
		}
	}
}

func TestNewIssueURL(t *testing.T) {
	b := bugContent{Component: "1363614", Title: "Release siso v1.5.7", Description: "line one\nline two"}
	u, err := url.Parse(newIssueURL(b))
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "issuetracker.google.com" || u.Path != "/issues/new" {
		t.Fatalf("unexpected target: %s://%s%s", u.Scheme, u.Host, u.Path)
	}
	q := u.Query()
	if got := q.Get("component"); got != b.Component {
		t.Errorf("component = %q; want %q", got, b.Component)
	}
	if got := q.Get("title"); got != b.Title {
		t.Errorf("title = %q; want %q", got, b.Title)
	}
	// Newlines and spaces in the description must survive the round-trip.
	if got := q.Get("description"); got != b.Description {
		t.Errorf("description = %q; want %q", got, b.Description)
	}
}

func TestNewIssueURLOmitsEmptyComponent(t *testing.T) {
	u, err := url.Parse(newIssueURL(bugContent{Title: "t", Description: "d"}))
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Has("component") {
		t.Errorf("empty component should be omitted from the link: %s", u)
	}
}
