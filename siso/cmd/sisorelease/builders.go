// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// sisoCommitRE pulls the siso source commit from the `check siso version` step
// log, which prints a chromium.googlesource.com/build/+/<sha> link. The build
// repo (chromium/build) is the siso repo, so this is the commit we release.
var sisoCommitRE = regexp.MustCompile(`googlesource\.com/build/\+/([0-9a-f]{40})`)

// sisoVersionLineRE pulls the version string, e.g. the "v1.5.19" in
// "siso v1.5.19".
var sisoVersionLineRE = regexp.MustCompile(`(?m)^siso (v\d+\.\d+\.\d+)`)

// parseSisoVersionLog extracts the siso source commit and version string from
// the output of `siso version` (the recipe's "check siso version" step).
func parseSisoVersionLog(log string) (commit, version string) {
	if m := sisoCommitRE.FindStringSubmatch(log); m != nil {
		commit = m[1]
	}
	if m := sisoVersionLineRE.FindStringSubmatch(log); m != nil {
		version = m[1]
	}
	return commit, version
}

// bbBuild is the subset of the buildbucket Build proto we read from `bb -json`.
type bbBuild struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Status string `json:"status"`
	Input  struct {
		GitilesCommit struct {
			ID string `json:"id"`
		} `json:"gitilesCommit"`
	} `json:"input"`
}

func firstJSONLine(out string) string {
	out = strings.TrimSpace(out)
	if i := strings.IndexByte(out, '\n'); i >= 0 {
		return out[:i]
	}
	return out
}

// latestEndedBuild returns the most recent finished build of a builder.
func latestEndedBuild(ctx context.Context, run cmdRunner, builderPath string) (bbBuild, error) {
	out, err := run(ctx, "bb", "ls", "-n", "1", "-status", "ended", "-json", builderPath)
	if err != nil {
		return bbBuild{}, err
	}
	line := firstJSONLine(out)
	if line == "" {
		return bbBuild{}, fmt.Errorf("no ended builds for %s", builderPath)
	}
	var b bbBuild
	if err := json.Unmarshal([]byte(line), &b); err != nil {
		return bbBuild{}, fmt.Errorf("parse %s build: %w", builderPath, err)
	}
	return b, nil
}

// sisoCommitForBuild reads the siso commit and version a build ran, from its
// "check siso version" step log.
func sisoCommitForBuild(ctx context.Context, run cmdRunner, buildID string) (commit, version string, err error) {
	out, err := run(ctx, "bb", "log", buildID, "check siso version")
	if err != nil {
		return "", "", err
	}
	commit, version = parseSisoVersionLog(out)
	return commit, version, nil
}

// chromiumCIBuilder maps a siso build-perf builder to a representative chromium
// CI builder on the main console, used to tell whether a red siso build was
// actually chromium's fault. Empty when there is no obvious mapping.
//
// Names come from infra/config (the "chromium" main console). Adjust if the
// team prefers different reference builders.
func chromiumCIBuilder(sisoBuilder string) string {
	switch sisoBuilder {
	case "linux-build-perf-siso":
		return "Linux Builder"
	case "mac-build-perf-siso":
		return "Mac Builder"
	case "win-build-perf-siso", "win-build-perf-ci-siso":
		return "Win x64 Builder"
	case "linux-chromeos-build-perf-siso":
		return "linux-chromeos-rel"
	case "android-build-perf-siso":
		return "android-arm64-rel"
	}
	return ""
}

// chromiumStatusAt returns the status of a chromium CI builder at a chromium
// commit and whether such a build was found. CI builders do not build every
// commit, so "not found" is common and leaves the cross-check inconclusive.
func chromiumStatusAt(ctx context.Context, run cmdRunner, ciBuilder, commit string) (status string, found bool, err error) {
	tag := "buildset:commit/gitiles/chromium.googlesource.com/chromium/src/+/" + commit
	out, err := run(ctx, "bb", "ls", "-n", "1", "-status", "ended", "-json", "-t", tag, "chromium/ci/"+ciBuilder)
	if err != nil {
		return "", false, err
	}
	line := firstJSONLine(out)
	if line == "" {
		return "", false, nil
	}
	var b bbBuild
	if err := json.Unmarshal([]byte(line), &b); err != nil {
		return "", false, err
	}
	return b.Status, true, nil
}

// builderResult is the assessed state of one siso builder's latest build.
type builderResult struct {
	Builder        string
	Status         string // SUCCESS, FAILURE, INFRA_FAILURE, or ERROR if unfetchable
	ChromiumCommit string
	SisoCommit     string
	SisoVersion    string
	// ChromiumCheck classifies a non-green build via the main waterfall:
	// "broken" chromium also red (not siso's fault), "ok" chromium green
	// (siso-attributable), "unknown" no chromium build at that commit.
	ChromiumCheck string
}

func (r builderResult) green() bool { return r.Status == "SUCCESS" }

// sisoAtFault reports whether a non-green builder's failure is attributable to
// siso, i.e. chromium itself was not broken at that commit.
func (r builderResult) sisoAtFault() bool {
	return !r.green() && r.ChromiumCheck != "broken"
}

// checkSisoBuilders assesses each builder's latest build: its status, the siso
// commit it ran, and (for failures) whether chromium itself was broken. It
// prints a line per builder and returns the results for the gate.
func checkSisoBuilders(ctx context.Context, run cmdRunner, out io.Writer, builders []string) []builderResult {
	results := make([]builderResult, 0, len(builders))
	for _, b := range builders {
		r := builderResult{Builder: b, Status: "ERROR"}
		build, err := latestEndedBuild(ctx, run, "chromium/build/"+b)
		if err != nil {
			fmt.Fprintf(out, "  %-30s  ERROR   (%v)\n", b, err)
			results = append(results, r)
			continue
		}
		r.Status = build.Status
		r.ChromiumCommit = build.Input.GitilesCommit.ID
		if commit, version, err := sisoCommitForBuild(ctx, run, build.ID); err == nil {
			r.SisoCommit, r.SisoVersion = commit, version
		}
		if !r.green() {
			r.ChromiumCheck = "unknown"
			if ci := chromiumCIBuilder(b); ci != "" && r.ChromiumCommit != "" {
				if status, found, err := chromiumStatusAt(ctx, run, ci, r.ChromiumCommit); err == nil && found {
					if status == "SUCCESS" {
						r.ChromiumCheck = "ok"
					} else {
						r.ChromiumCheck = "broken"
					}
				}
			}
		}
		results = append(results, r)
		printBuilderResult(out, r)
	}
	return results
}

func printBuilderResult(out io.Writer, r builderResult) {
	siso := strings.TrimSpace(r.SisoVersion + " " + shortSHA(r.SisoCommit))
	switch {
	case r.green():
		fmt.Fprintf(out, "  %-30s  SUCCESS   siso %s\n", r.Builder, siso)
	case r.ChromiumCheck == "broken":
		fmt.Fprintf(out, "  %-30s  %s   siso %s   (chromium broken at %s; not siso's fault)\n", r.Builder, r.Status, siso, shortSHA(r.ChromiumCommit))
	case r.ChromiumCheck == "ok":
		fmt.Fprintf(out, "  %-30s  %s   siso %s   (chromium GREEN at %s; siso-attributable)\n", r.Builder, r.Status, siso, shortSHA(r.ChromiumCommit))
	default:
		fmt.Fprintf(out, "  %-30s  %s   siso %s   (chromium unknown at %s; check g/main console)\n", r.Builder, r.Status, siso, shortSHA(r.ChromiumCommit))
	}
}

func shortSHA(s string) string {
	if s == "" {
		return "?"
	}
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// missingGreenCommits returns the distinct green-builder siso commits that are
// absent from the local repo, so commit ancestry can't be resolved for them.
func missingGreenCommits(ctx context.Context, run cmdRunner, repo string, results []builderResult) []string {
	seen := map[string]bool{}
	var missing []string
	for _, r := range results {
		if !r.green() || r.SisoCommit == "" || seen[r.SisoCommit] {
			continue
		}
		seen[r.SisoCommit] = true
		if _, err := run(ctx, "git", "-C", repo, "cat-file", "-e", r.SisoCommit); err != nil {
			missing = append(missing, r.SisoCommit)
		}
	}
	return missing
}

// countGreenBuilders returns how many builders' latest build succeeded.
func countGreenBuilders(results []builderResult) int {
	n := 0
	for _, r := range results {
		if r.green() {
			n++
		}
	}
	return n
}

// sisoAttributableFailures lists builders whose latest build failed for a
// reason not explained by chromium being broken.
func sisoAttributableFailures(results []builderResult) []string {
	var bad []string
	for _, r := range results {
		if r.sisoAtFault() {
			bad = append(bad, r.Builder)
		}
	}
	return bad
}
