// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// buganizerBase is the Issue Tracker / Buganizer API host.
const buganizerBase = "https://issuetracker.googleapis.com"

// buganizerScope is the OAuth scope the API requires.
const buganizerScope = "https://www.googleapis.com/auth/buganizer"

// apiBugFiler creates the release bug and chains it via the Issue Tracker API,
// instead of printing a manual link. It posts the two comments the team uses:
// the create call's description is comment 1 ("candidate <sha>" + changelog),
// and a comment on the previous release's bug is comment 2 ("next b/<new>").
//
// NOTE: the create field set (status/type/priority/severity) and the
// add-comment endpoint (:modify) are the documented v1 shape but are unverified
// against internal Buganizer; expect to adjust them after the first real run.
type apiBugFiler struct {
	client       *http.Client
	base         string                                // API host; overridable in tests
	token        func(context.Context) (string, error) // bearer token source
	quotaProject string                                // X-Goog-User-Project, if the API needs a quota project
	out          io.Writer
}

func (a apiBugFiler) File(ctx context.Context, b bugContent) (string, error) {
	create := map[string]any{
		"issueState": map[string]any{
			"componentId": b.Component,
			"title":       b.Title,
			"status":      "NEW",
			"type":        "BUG",
			"priority":    "P2",
			"severity":    "S2",
		},
		"issueComment": map[string]any{"comment": b.Description},
	}
	var created struct {
		IssueID string `json:"issueId"`
	}
	if err := a.do(ctx, "/v1/issues", create, &created); err != nil {
		return "", fmt.Errorf("create issue: %w", err)
	}
	if created.IssueID == "" {
		return "", fmt.Errorf("create issue: response had no issueId")
	}
	fmt.Fprintf(a.out, "  created release bug b/%s\n", created.IssueID)

	if b.PrevBug != "" {
		chain := map[string]any{"issueComment": map[string]any{"comment": "next b/" + created.IssueID}}
		if err := a.do(ctx, "/v1/issues/"+b.PrevBug+":modify", chain, nil); err != nil {
			return created.IssueID, fmt.Errorf("chain comment on b/%s: %w", b.PrevBug, err)
		}
		fmt.Fprintf(a.out, "  chained: added 'next b/%s' to b/%s\n", created.IssueID, b.PrevBug)
	}
	return created.IssueID, nil
}

// do POSTs body as JSON to path and decodes a 2xx response into out (if non-nil).
func (a apiBugFiler) do(ctx context.Context, path string, body, out any) error {
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+path, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	tok, err := a.token(ctx)
	if err != nil {
		return fmt.Errorf("auth token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	if a.quotaProject != "" {
		req.Header.Set("X-Goog-User-Project", a.quotaProject)
	}
	client := a.client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	if out != nil {
		if err := json.Unmarshal(rb, out); err != nil {
			return fmt.Errorf("parse response: %w", err)
		}
	}
	return nil
}
