// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
)

// bugContent is the release-tracking bug filed in Buganizer. One bug is
// created per release; its id goes into the DEPS roll's Bug: trailer, so it
// must exist before the roll commit is rendered.
type bugContent struct {
	Component   string
	Title       string
	Description string
	PrevBug     string // previous release's bug, for the "next b/<new>" chain note
}

// previousReleaseBug finds the buganizer id of the previous release from its
// chromium DEPS roll commit ("siso: update to version <prevVersion>") on
// origin/main, reading the Bug: trailer. Empty if that commit is not on
// origin/main yet (the previous roll has not landed) or has no Bug: line.
func previousReleaseBug(ctx context.Context, run cmdRunner, chromiumRepo, prevVersion string) string {
	pattern := "^siso: update to version " + strings.ReplaceAll(prevVersion, ".", `\.`)
	out, err := run(ctx, "git", "-C", chromiumRepo, "log", "-1", "origin/main", "--grep="+pattern, "--format=%b")
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Bug:"); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

// releaseBug derives the bug content from the release candidate. The title is
// "Rollout <version>". The description is the bug's first comment: "candidate
// <sha>" followed by the same git-log block the roll commit carries, in a code
// fence. A second comment ("next b/<id>") chaining to the following release's
// bug is added by hand (see manualBugFiler).
func releaseBug(c candidate, component string) bugContent {
	return bugContent{
		Component:   component,
		Title:       fmt.Sprintf("Rollout %s", c.Version),
		Description: fmt.Sprintf("candidate %s\n\n```\n%s\n```\n", c.SHA, changelogBlock(c)),
	}
}

// newIssueURL builds a Buganizer "new issue" link with fields pre-filled, so a
// human can review and submit without retyping anything.
func newIssueURL(b bugContent) string {
	q := url.Values{}
	if b.Component != "" {
		q.Set("component", b.Component)
	}
	q.Set("title", b.Title)
	q.Set("description", b.Description)
	return "https://issuetracker.google.com/issues/new?" + q.Encode()
}

// bugFiler turns release bug content into a filed bug id.
type bugFiler interface {
	// File files the bug and returns its id. An empty id with no error means
	// the caller must finish creation by hand (the manual filer below) and
	// re-run with -bug <id>.
	File(ctx context.Context, b bugContent) (id string, err error)
}

// manualBugFiler prints a pre-filled "new issue" link for a human to submit.
// It sidesteps the Issue Tracker API, which is not reachable through
// luci-auth's OAuth client project. An API-backed filer can implement bugFiler
// later, once a service account is allowlisted for the API.
type manualBugFiler struct{ out io.Writer }

func (m manualBugFiler) File(_ context.Context, b bugContent) (string, error) {
	fmt.Fprint(m.out, "create this bug, then re-run with -bug <id>:\n\n")
	fmt.Fprintf(m.out, "  %s\n\n", newIssueURL(b))
	if b.Component == "" {
		fmt.Fprint(m.out, "  (no -component set: link omits the component; pass -component <id>)\n\n")
	}
	fmt.Fprintf(m.out, "  title     : %s\n", b.Title)
	fmt.Fprintf(m.out, "  component : %s\n\n", b.Component)
	fmt.Fprint(m.out, b.Description)
	fmt.Fprint(m.out, "\n(if the link is too long to open, copy the title/description above into the bug)\n")
	prev := "the previous release's bug"
	if b.PrevBug != "" {
		prev = "the previous release's bug b/" + b.PrevBug
	}
	fmt.Fprintf(m.out, "then chain it: add a second comment 'next b/<this new bug id>' to %s,\n", prev)
	fmt.Fprint(m.out, "and re-run this tool with -bug <this new bug id>.\n")
	return "", nil
}
