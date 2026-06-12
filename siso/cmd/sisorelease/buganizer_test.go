// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPIBugFiler(t *testing.T) {
	var paths []string
	var createBody, commentBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v1/issues" {
			_ = json.Unmarshal(body, &createBody)
			_, _ = w.Write([]byte(`{"issueId":"555000111"}`))
			return
		}
		_ = json.Unmarshal(body, &commentBody) // the :modify chain comment
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	a := apiBugFiler{
		base:  srv.URL,
		out:   io.Discard,
		token: func(context.Context) (string, error) { return "fake-token", nil },
	}
	bc := bugContent{
		Component:   "1363614",
		Title:       "Rollout v1.5.20",
		Description: "candidate abc123\n\n```\n% git log ...\n```\n",
		PrevBug:     "490923043",
	}
	id, err := a.File(context.Background(), bc)
	if err != nil {
		t.Fatal(err)
	}
	if id != "555000111" {
		t.Fatalf("id = %q; want 555000111", id)
	}

	// Create: description is comment 1, component/title set.
	st, _ := createBody["issueState"].(map[string]any)
	if st["componentId"] != "1363614" || st["title"] != "Rollout v1.5.20" {
		t.Errorf("create issueState = %v", st)
	}
	ic, _ := createBody["issueComment"].(map[string]any)
	if s, _ := ic["comment"].(string); !strings.Contains(s, "candidate abc123") {
		t.Errorf("create comment = %v", ic)
	}

	// Comment 2: "next b/<new>" posted to the previous bug.
	if len(paths) != 2 || paths[1] != "/v1/issues/490923043:modify" {
		t.Fatalf("paths = %v", paths)
	}
	cc, _ := commentBody["issueComment"].(map[string]any)
	if cc["comment"] != "next b/555000111" {
		t.Errorf("chain comment = %v", cc)
	}
}

func TestAPIBugFilerNoPrevBug(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte(`{"issueId":"42"}`))
	}))
	defer srv.Close()

	a := apiBugFiler{base: srv.URL, out: io.Discard, token: func(context.Context) (string, error) { return "t", nil }}
	id, err := a.File(context.Background(), bugContent{Component: "1", Title: "Rollout v1.5.1", Description: "d"})
	if err != nil {
		t.Fatal(err)
	}
	if id != "42" {
		t.Errorf("id = %q; want 42", id)
	}
	if len(paths) != 1 {
		t.Errorf("with no PrevBug there should be no chain comment: %v", paths)
	}
}

func TestAPIBugFilerHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"nope"}}`))
	}))
	defer srv.Close()

	a := apiBugFiler{base: srv.URL, out: io.Discard, token: func(context.Context) (string, error) { return "t", nil }}
	if _, err := a.File(context.Background(), bugContent{Component: "1", Title: "x", Description: "d"}); err == nil {
		t.Error("a non-2xx response should be an error")
	}
}
