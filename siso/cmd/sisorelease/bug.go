// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"fmt"
	"io"
	"net/url"
	"strings"
)

// rolloutStepsDoc is the go-link to the siso rollout runbook. It is the second
// line of every release bug's description.
const rolloutStepsDoc = "go/siso-development?#roll-out-process"

// printReleaseBugSteps prints the manual Buganizer steps for a release.
//
// This release's own bug (currentBug) was created during the PREVIOUS release,
// so its description already chains back to the prior release. The steps here
// are: add the candidate + changelog as a comment, create the NEXT release's
// bug now (its description chains back to this one), and chain this bug forward
// to it. All steps are manual links/text because the Issue Tracker API needs
// allowlisted auth we do not have.
func printReleaseBugSteps(out io.Writer, c candidate, currentBug, component string) {
	cur := "this release's bug"
	if currentBug != "" {
		cur = "b/" + currentBug
	}
	next, _ := nextPatchVersion(c.Version)

	// The next bug's description chains back to this release: "previous
	// b/<this bug> Rollout <this version>" plus the runbook link.
	prev := currentBug
	if prev == "" {
		prev = "<this release's bug id>"
	}
	nextDesc := fmt.Sprintf("previous b/%s Rollout %s\nSteps: %s", prev, c.Version, rolloutStepsDoc)

	fmt.Fprintf(out, "this release uses %s (created during the previous release).\n\n", cur)

	fmt.Fprintf(out, "add a comment to %s with the release info:\n", cur)
	fmt.Fprintf(out, "candidate %s\n\n```\n%s\n```\n\n", c.SHA, changelogBlock(c))

	fmt.Fprint(out, "create the NEXT release's bug now (the next rollout will use it):\n")
	fmt.Fprintf(out, "  title       : Rollout %s\n", next)
	fmt.Fprintf(out, "  description : %s\n", indentLines(nextDesc, "                "))
	fmt.Fprintf(out, "  link        : %s\n\n", newIssueURL(component, "Rollout "+next, nextDesc))

	fmt.Fprintf(out, "then add a comment to %s chaining forward:\n", cur)
	fmt.Fprint(out, "  next b/<the new bug id>\n")
}

// indentLines indents every line of s after the first with prefix, so a
// multi-line value lines up under a "key : value" label.
func indentLines(s, prefix string) string {
	return strings.ReplaceAll(s, "\n", "\n"+prefix)
}

// newIssueURL builds a Buganizer "new issue" link with the given fields
// pre-filled (description omitted when empty).
func newIssueURL(component, title, description string) string {
	q := url.Values{}
	if component != "" {
		q.Set("component", component)
	}
	q.Set("title", title)
	if description != "" {
		q.Set("description", description)
	}
	return "https://issuetracker.google.com/issues/new?" + q.Encode()
}
