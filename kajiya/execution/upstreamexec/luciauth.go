// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// luciAuthScopes are the OAuth2 scopes we request from luci-auth.
// cloud-platform is required for Google RBE; userinfo.email mirrors what
// Siso requests so the token is interchangeable with builds running there.
var luciAuthScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
}

// luciAuthTokenSource returns OAuth2 access tokens by shelling out to
// `luci-auth token --json-output -`. It is a deliberately minimal port of
// Siso's auth/cred/luci_auth.go that supports only the cloud-platform scope
// path; we don't replicate luci-auth's `context` mode or email-info caching.
type luciAuthTokenSource struct {
	binPath string
}

// newLuciAuthTokenSource looks up `luci-auth` on PATH and returns a
// reusable oauth2.TokenSource. Tokens are cached until expiry by
// oauth2.ReuseTokenSource.
func newLuciAuthTokenSource() (oauth2.TokenSource, error) {
	path, err := exec.LookPath("luci-auth")
	if err != nil {
		return nil, fmt.Errorf("luci-auth not found in PATH: %w", err)
	}
	return oauth2.ReuseTokenSource(nil, &luciAuthTokenSource{binPath: path}), nil
}

// luciAuthTokenResponse is the JSON shape `luci-auth token --json-output -` writes.
//
//	{"token":"ya29.…","expiry":1745678901}
type luciAuthTokenResponse struct {
	Token  string `json:"token"`
	Expiry int64  `json:"expiry"`
}

// Token implements oauth2.TokenSource by invoking `luci-auth token`.
func (ts *luciAuthTokenSource) Token() (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	args := []string{
		"token",
		"--json-output", "-",
		"--scopes", strings.Join(luciAuthScopes, " "),
	}
	cmd := exec.CommandContext(ctx, ts.binPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// "Not logged in." is the most common failure; surface stderr so the
		// user knows to run `luci-auth login`.
		return nil, fmt.Errorf("luci-auth token failed: %w\nstderr: %s", err, stderr.String())
	}

	var resp luciAuthTokenResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return nil, fmt.Errorf("failed to parse luci-auth response %q: %w", stdout.Bytes(), err)
	}
	if resp.Token == "" {
		return nil, fmt.Errorf("luci-auth returned an empty token")
	}
	return &oauth2.Token{
		AccessToken: resp.Token,
		Expiry:      time.Unix(resp.Expiry, 0),
		TokenType:   "Bearer",
	}, nil
}
