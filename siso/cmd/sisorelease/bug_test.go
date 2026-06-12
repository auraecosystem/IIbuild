// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"net/url"
	"strings"
	"testing"
)

func TestReleaseBug(t *testing.T) {
	c := candidate{
		SHA:       "87bad442ede1c60700dfabef5862c4a584621734",
		Version:   "v1.5.18",
		PrevTag:   "siso/v1.5.17",
		Changelog: "abc1234 siso: fix one\ndef5678 siso: fix two",
	}
	b := releaseBug(c, "1363614")

	if b.Title != "Release siso v1.5.18" {
		t.Errorf("Title = %q", b.Title)
	}
	if b.Component != "1363614" {
		t.Errorf("Component = %q", b.Component)
	}
	for _, want := range []string{"siso/v1.5.18", c.SHA, "siso/v1.5.17", "abc1234 siso: fix one", "def5678 siso: fix two"} {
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
