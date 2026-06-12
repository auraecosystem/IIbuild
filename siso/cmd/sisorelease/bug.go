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
}

// releaseBug derives the bug content from the release candidate.
//
// This title and description layout is provisional: the real release-bug
// format is in internal Buganizer and has not been confirmed. Adjust here once
// it is; nothing else depends on the wording.
func releaseBug(c candidate, component string) bugContent {
	var d strings.Builder
	fmt.Fprintf(&d, "Releasing siso %s.\n\n", c.Version)
	fmt.Fprintf(&d, "Tag:    siso/%s\n", c.Version)
	fmt.Fprintf(&d, "Commit: %s\n", c.SHA)
	fmt.Fprintf(&d, "Roll:   chromium and android DEPS -> git_revision:%s\n\n", c.SHA)
	fmt.Fprintf(&d, "Changes since %s (siso/ only):\n%s\n", c.PrevTag, c.Changelog)
	return bugContent{
		Component:   component,
		Title:       fmt.Sprintf("Release siso %s", c.Version),
		Description: d.String(),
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
	return "", nil
}
