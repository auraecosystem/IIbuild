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
	"strconv"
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
	Output struct {
		Properties struct {
			GotRevision   string `json:"got_revision"`
			GotRevisionCp string `json:"got_revision_cp"`
		} `json:"properties"`
	} `json:"output"`
}

// chromiumCommit returns the chromium revision the build actually checked out
// (got_revision) and therefore compiled, which is what a chromium-fault
// cross-check must look at. The triggering gitiles commit can differ (these
// builders sync via bot_update), so fall back to it only when got_revision is
// absent.
func (b bbBuild) chromiumCommit() string {
	if b.Output.Properties.GotRevision != "" {
		return b.Output.Properties.GotRevision
	}
	return b.Input.GitilesCommit.ID
}

// cipRE extracts the numeric commit position from a got_revision_cp value like
// "refs/heads/main@{#1648606}".
var cipRE = regexp.MustCompile(`@\{#(\d+)\}`)

// position returns the chromium commit position the build compiled, and whether
// it was present. Positions give a cheap total order over main commits without
// needing the (large, possibly stale) chromium repo checked out locally.
func (b bbBuild) position() (int, bool) {
	m := cipRE.FindStringSubmatch(b.Output.Properties.GotRevisionCp)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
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
	out, err := run(ctx, "bb", "ls", "-n", "1", "-status", "ended", "-p", "-json", builderPath)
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

// chromiumCIBuilder maps a siso build-perf builder to the chromium CI builder
// that compiles the same platform, used to tell whether a red siso build was
// actually chromium's fault. Empty when there is no obvious mapping.
//
// Each siso builder mirrors a CQ "*-compilator"; the value here is the
// corresponding chromium/ci compile builder (the *-rel names are CQ-only and
// have no CI builder). Verified to exist via bb. Adjust if these are renamed.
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
		return "Android arm64 Builder (dbg)"
	case "ios-build-perf-siso":
		return "ios-simulator"
	}
	return ""
}

// chromiumHealthAround classifies chromium's health around commit position pos
// using a CI builder's recent builds. Chromium CI batches many commits per
// build, so one at exactly pos rarely exists; instead it brackets pos with the
// nearest build at or before and at or after. Chromium red on either side means
// chromium was broken near pos (so a siso failure there is not siso's fault);
// green on both sides means chromium was healthy bracketing pos. Returns the
// check ("broken"/"ok"/"unknown") and a human-readable detail.
func chromiumHealthAround(ctx context.Context, run cmdRunner, ciBuilder string, pos int) (check, detail string) {
	out, err := run(ctx, "bb", "ls", "-n", "100", "-status", "ended", "-p", "-json", "chromium/ci/"+ciBuilder)
	if err != nil {
		return "unknown", ""
	}
	type nearBuild struct {
		pos    int
		status string
	}
	var before, after *nearBuild
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var b bbBuild
		if json.Unmarshal([]byte(line), &b) != nil {
			continue
		}
		p, ok := b.position()
		if !ok {
			continue
		}
		nb := nearBuild{p, b.Status}
		if p <= pos && (before == nil || p > before.pos) {
			before = &nb
		}
		if p >= pos && (after == nil || p < after.pos) {
			after = &nb
		}
	}
	if before == nil && after == nil {
		return "unknown", "no nearby chromium builds"
	}
	var sb strings.Builder
	sb.WriteString(ciBuilder)
	if before != nil {
		fmt.Fprintf(&sb, " <=#%d %s", before.pos, before.status)
	}
	if after != nil {
		fmt.Fprintf(&sb, " >=#%d %s", after.pos, after.status)
	}
	detail = sb.String()
	switch {
	case (before != nil && before.status != "SUCCESS") || (after != nil && after.status != "SUCCESS"):
		return "broken", detail
	case before != nil && after != nil:
		return "ok", detail
	default:
		// Only one side is known and it is green: pos is not bracketed, so we
		// cannot tell whether chromium broke in the unobserved direction.
		return "unknown", detail
	}
}

// builderResult is the assessed state of one siso builder's latest build.
type builderResult struct {
	Builder        string
	Status         string // SUCCESS, FAILURE, INFRA_FAILURE, or ERROR if unfetchable
	ChromiumCommit string
	SisoCommit     string
	SisoVersion    string
	// ChromiumCheck classifies a non-green build via the main waterfall:
	// "broken" chromium also red near the commit (not siso's fault), "ok"
	// chromium green bracketing it (siso-attributable), "unknown" can't tell.
	ChromiumCheck  string
	ChromiumDetail string // the bracketing chromium builds, for display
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
		r.ChromiumCommit = build.chromiumCommit()
		if commit, version, err := sisoCommitForBuild(ctx, run, build.ID); err == nil {
			r.SisoCommit, r.SisoVersion = commit, version
		}
		if !r.green() {
			r.ChromiumCheck = "unknown"
			if ci := chromiumCIBuilder(b); ci != "" {
				if pos, ok := build.position(); ok {
					r.ChromiumCheck, r.ChromiumDetail = chromiumHealthAround(ctx, run, ci, pos)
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
		fmt.Fprintf(out, "  %-30s  %s   siso %s   (chromium broken near %s [%s]; not siso's fault)\n", r.Builder, r.Status, siso, shortSHA(r.ChromiumCommit), r.ChromiumDetail)
	case r.ChromiumCheck == "ok":
		fmt.Fprintf(out, "  %-30s  %s   siso %s   (chromium GREEN around %s [%s]; siso-attributable)\n", r.Builder, r.Status, siso, shortSHA(r.ChromiumCommit), r.ChromiumDetail)
	default:
		fmt.Fprintf(out, "  %-30s  %s   siso %s   (chromium status undetermined near %s; check g/main console)\n", r.Builder, r.Status, siso, shortSHA(r.ChromiumCommit))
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

// sisoAttributableFailures returns the builders whose latest build failed for a
// reason not explained by chromium being broken.
func sisoAttributableFailures(results []builderResult) []builderResult {
	var bad []builderResult
	for _, r := range results {
		if r.sisoAtFault() {
			bad = append(bad, r)
		}
	}
	return bad
}

// describeFailures formats failing builders with their failure kind, e.g.
// "ios-build-perf-siso (INFRA_FAILURE), foo (FAILURE)".
func describeFailures(failures []builderResult) string {
	parts := make([]string, len(failures))
	for i, r := range failures {
		parts[i] = fmt.Sprintf("%s (%s)", r.Builder, r.Status)
	}
	return strings.Join(parts, ", ")
}
