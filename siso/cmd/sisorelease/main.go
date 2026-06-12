// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Command sisorelease prepares a siso release from a single commit.
//
// A release is fully determined by one commit SHA: the version comes from
// siso/main.go at that commit, the changelog is the siso/ log since the last
// release tag, and that same SHA becomes the git_revision pinned in the
// chromium and android DEPS files. sisorelease resolves the candidate and
// prints what the release would contain, including the exact DEPS roll commit
// message, so none of it has to be assembled by hand.
//
// The default is a dry-run plan. With -execute it performs the release: tag the
// build repo, file+chain the buganizer bug (-bug-api) or print a link, roll the
// DEPS into chromium/android, and open the next version-bump CL. Every step is
// idempotent, so a failed run can be re-run after the fix.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// fetchOriginMain updates origin/main in a checkout so the tool reads and rolls
// from current upstream. withTags also refreshes tags, which fetching a branch
// does not do reliably; the build repo needs it so latestReleaseTag sees the
// current siso/v* release tags rather than a stale local set. Best-effort: a
// failure is reported, not fatal.
func fetchOriginMain(ctx context.Context, dir, label string, withTags bool) {
	fmt.Printf("fetching %s origin/main ...\n", label)
	args := []string{"-C", dir, "fetch", "origin", "main"}
	if withTags {
		args = append(args, "--tags")
	}
	if _, err := execRunner(ctx, "git", args...); err != nil {
		fmt.Printf("  warning: fetch failed (%v); continuing with local refs\n", err)
	}
}

// sisoBuilders are the chromium.build console builders that exercise siso.
// Greenness across them is the manual gate the release currently relies on.
var sisoBuilders = []string{
	"android-build-perf-siso",
	"ios-build-perf-siso",
	"linux-build-perf-siso",
	"linux-chromeos-build-perf-siso",
	"mac-build-perf-siso",
	"win-build-perf-siso",
	"win-build-perf-ci-siso",
}

func main() {
	repo := flag.String("repo", ".", "path to the chromium/build checkout (siso lives under siso/)")
	ref := flag.String("commit", "", "release candidate commit (any git ref); default: newest commit green on all builders")
	bug := flag.String("bug", "", "buganizer id for the Bug: trailer; if empty, a pre-filled new-issue link is printed")
	component := flag.String("component", "", "buganizer component id for the release bug")
	bugAPI := flag.Bool("bug-api", false, "create+chain the release bug via the Issue Tracker API instead of printing a manual link")
	bugQuotaProject := flag.String("bug-quota-project", "", "with -bug-api, X-Goog-User-Project quota project for the Issue Tracker API")
	chromium := flag.String("chromium", "", "path to the chromium/src checkout to roll siso_version into")
	android := flag.String("android", "", "path to the android checkout (or its DEPS file) to roll siso_version into")
	checkBuilders := flag.Bool("check-builders", false, "query buildbucket for the chromium.build siso builders' latest status")
	execute := flag.Bool("execute", false, "perform the release (tag + roll CLs); without it, only print the plan")
	skipTag := flag.Bool("skip-tag", false, "with -execute, do not create/push the siso/vX.Y.Z tag")
	noUpload := flag.Bool("no-upload", false, "with -execute, make the commit(s) but do not git cl upload")
	skipBump := flag.Bool("skip-bump", false, "with -execute, do not create the post-release version-bump CL")
	gclientSync := flag.Bool("gclient-sync", false, "with -execute, run `gclient sync -D` on a roll target before upload (slow; needs depot_tools)")
	force := flag.Bool("force", false, "with -execute, proceed despite siso-attributable builder failures")
	fetch := flag.Bool("fetch", true, "git fetch origin/main first so builder commits and tags are present for ancestry")
	flag.Parse()

	opts := options{
		repo:            *repo,
		ref:             *ref,
		bug:             *bug,
		component:       *component,
		bugAPI:          *bugAPI,
		bugQuotaProject: *bugQuotaProject,
		chromium:        *chromium,
		android:         *android,
		checkBuilders:   *checkBuilders,
		execute:         *execute,
		skipTag:         *skipTag,
		noUpload:        *noUpload,
		skipBump:        *skipBump,
		gclientSync:     *gclientSync,
		force:           *force,
		fetch:           *fetch,
	}
	if err := run(context.Background(), opts); err != nil {
		fmt.Fprintln(os.Stderr, "sisorelease:", err)
		os.Exit(1)
	}
}

// options holds the parsed command-line inputs.
type options struct {
	repo            string // chromium/build checkout (the siso repo)
	ref             string // release candidate commit
	bug             string // buganizer id, if already filed
	component       string // buganizer component for a new release bug
	bugAPI          bool   // create+chain the bug via the Issue Tracker API
	bugQuotaProject string // X-Goog-User-Project for the API, if needed
	chromium        string // chromium/src checkout to roll into, if any
	android         string // android checkout to roll into, if any
	checkBuilders   bool
	execute         bool // perform side effects rather than only planning
	skipTag         bool // with execute, skip the tag
	noUpload        bool // with execute, skip git cl upload
	skipBump        bool // with execute, skip the version-bump CL
	gclientSync     bool // with execute, gclient sync -D a roll target before upload
	force           bool // with execute, ignore siso-attributable builder failures
	fetch           bool // git fetch origin/main before assessing
}

func run(ctx context.Context, o options) error {
	anc := gitAncestry(o.repo)

	// Fetch first so the build repo (for builder commits, tags, ancestry) and
	// the roll targets (chromium/android, read and rolled from origin/main) are
	// current. This only updates remote-tracking refs (no working-tree or
	// local-branch changes); skip it with -fetch=false for offline runs.
	if o.fetch {
		fetchOriginMain(ctx, o.repo, "build repo", true) // tags: latestReleaseTag needs current siso/v*
		for _, t := range rollTargets(o.chromium, o.android) {
			// No --tags for roll targets: chromium has a huge tag set and we
			// only need its origin/main.
			fetchOriginMain(ctx, filepath.Dir(t.DEPS), t.Name, false)
		}
	}

	// Assess the chromium.build siso builders up front when we need them: to
	// recommend a candidate, to validate one, or to gate execution.
	var results []builderResult
	if o.ref == "" || o.checkBuilders || o.execute {
		fmt.Print("--- chromium.build siso builders ---\n")
		results = checkSisoBuilders(ctx, execRunner, os.Stdout, sisoBuilders)
	}

	// Pick the release candidate: an explicit -commit, or the newest commit the
	// builders have collectively validated ("deploy latest green").
	ref := o.ref
	if ref == "" {
		rec := newestCoveredCommit(ctx, anc, results)
		if rec == "" {
			if miss := missingGreenCommits(ctx, execRunner, o.repo, results); len(miss) > 0 {
				short := make([]string, len(miss))
				for i, m := range miss {
					short[i] = shortSHA(m)
				}
				return fmt.Errorf("cannot recommend a candidate: the builders ran siso commit(s) %s that are not in %s, so commit ancestry (is a candidate included in each build?) can't be computed.\n"+
					"  fix: git -C %s fetch origin main   (the default -fetch does this; it may have failed above)\n"+
					"  or:  pass an explicit -commit <ref>",
					strings.Join(short, ", "), o.repo, o.repo)
			}
			return fmt.Errorf("cannot recommend a candidate: no builder has a green build yet; check the console or pass -commit <ref>")
		}
		ref = rec
		fmt.Printf("\nrecommended candidate: %s\n  newest commit green on all %d siso builders\n", rec, countGreenBuilders(results))
	}

	sha, subject, err := resolveCommit(ctx, execRunner, o.repo, ref)
	if err != nil {
		return err
	}
	version, err := readVersionID(ctx, execRunner, o.repo, sha)
	if err != nil {
		return err
	}
	prevTag, err := latestReleaseTag(ctx, execRunner, o.repo, version)
	if err != nil {
		return err
	}
	cl, err := changelog(ctx, execRunner, o.repo, prevTag, sha)
	if err != nil {
		return err
	}
	c := candidate{SHA: sha, Subject: subject, Version: version, PrevTag: prevTag, Changelog: cl}

	n := 0
	if cl != "" {
		n = strings.Count(cl, "\n") + 1
	}

	fmt.Print("\nsisorelease (dry-run)\n\n")
	fmt.Printf("  candidate : %s  %s\n", sha, subject)
	fmt.Printf("  version   : %s   (prev release: %s)\n", version, prevTag)
	fmt.Printf("  changelog : %d commit(s) under siso/ since %s\n", n, prevTag)
	fmt.Printf("  would tag : siso/%s -> %s\n", version, sha[:12])
	if cmp, err := compareVersions(version, strings.TrimPrefix(prevTag, "siso/")); err == nil && cmp <= 0 {
		fmt.Printf("  WARNING   : versionID %s is not newer than the last release %s; the candidate is\n", version, prevTag)
		fmt.Printf("              behind main, or siso/main.go needs its version bump before releasing\n")
	}

	// Candidate coverage against the builders (when they were assessed).
	candidateValidated := false
	if results != nil {
		cov := classifyCoverage(ctx, anc, sha, results)
		candidateValidated = candidateCovered(cov)
		inc, ahead, other := tallyCoverage(cov)
		switch {
		case candidateValidated:
			fmt.Printf("  coverage  : included in all %d green build(s): validated\n", len(cov))
		case len(cov) == 0:
			fmt.Print("  coverage  : no green builds to validate against\n")
		default:
			fmt.Printf("  coverage  : included in %d green build(s), ahead of %d, undetermined %d\n", inc, ahead, other)
			if rec := newestCoveredCommit(ctx, anc, results); rec != "" {
				fmt.Printf("  recommend : release %s (newest commit green on all builders)\n", rec)
				fmt.Printf("              re-run with -commit %s\n", rec)
			} else {
				fmt.Print("  recommend : could not resolve a common green commit; is the build repo fetched?\n")
			}
		}
		if fails := sisoAttributableFailures(results); len(fails) > 0 {
			fmt.Printf("  blockers  : siso-attributable failure(s): %s\n", describeFailures(fails))
			fmt.Print("              -execute refuses these; pass -force if chromium-caused (check g/main)\n")
		}
	}

	fmt.Print("\n--- release bug ---\n")
	bug := o.bug
	if bug == "" {
		bc := releaseBug(c, o.component)
		if o.chromium != "" {
			bc.PrevBug = previousReleaseBug(ctx, execRunner, o.chromium, strings.TrimPrefix(prevTag, "siso/v"))
		}
		var filer bugFiler = manualBugFiler{out: os.Stdout}
		if o.bugAPI {
			filer = apiBugFiler{
				base:         buganizerBase,
				quotaProject: o.bugQuotaProject,
				out:          os.Stdout,
				token: func(ctx context.Context) (string, error) {
					tok, err := execRunner(ctx, "luci-auth", "token", "-scopes", buganizerScope)
					return strings.TrimSpace(tok), err
				},
			}
		}
		// The API filer returns the new bug id and we proceed with it; the
		// manual filer returns "" (it printed a link), so the rest is a preview
		// with Bug: TODO until the human creates it and re-runs with -bug.
		bug, err = filer.File(ctx, bc)
		if err != nil {
			return err
		}
	} else {
		fmt.Printf("using existing bug: b/%s\n", bug)
	}

	fmt.Print("\n--- DEPS roll commit message (chromium + android) ---\n")
	fmt.Print(rollCommitMessage(c, bug))
	fmt.Print("-----------------------------------------------------\n")

	targets := rollTargets(o.chromium, o.android)
	if len(targets) == 0 {
		fmt.Print("\nno roll targets (-chromium <src> / -android <path|DEPS>); skipping DEPS diff\n")
	}
	prevTagSHA := ""
	if s, _, err := resolveCommit(ctx, execRunner, o.repo, prevTag); err == nil {
		prevTagSHA = s
	}
	for _, t := range targets {
		fmt.Printf("\n--- roll: %s  (%s, at origin/main) ---\n", t.Name, t.DEPS)
		oldVar, newVar, err := rollPlan(ctx, execRunner, t, sha)
		if err != nil {
			fmt.Printf("  cannot plan: %v\n", err)
			continue
		}
		fmt.Printf("  - %s\n", oldVar)
		fmt.Printf("  + %s\n", newVar)
		if cur := revFromVar(oldVar); prevTagSHA != "" && cur != "" && cur != prevTagSHA {
			fmt.Printf("  WARNING   : %s origin/main pins siso %s, not the last release %s (%s);\n", t.Name, shortSHA(cur), prevTag, shortSHA(prevTagSHA))
			fmt.Print("              the previous release's roll may not have landed yet, so this roll's\n")
			fmt.Print("              base and changelog could be wrong.\n")
		}
		fmt.Print("  steps:\n")
		for _, cmd := range rollCommands(t, version) {
			fmt.Printf("    %s\n", cmd)
		}
	}

	if o.execute {
		if fails := sisoAttributableFailures(results); len(fails) > 0 && !o.force {
			return fmt.Errorf("refusing to execute: siso-attributable builder failure(s): %s (use -force to override)", describeFailures(fails))
		}
		if !candidateValidated && !o.force {
			return fmt.Errorf("refusing to execute: candidate %s is not validated on all green builders (release the recommended commit above, or use -force)", sha[:12])
		}
		fmt.Print("\n=== EXECUTING (not a dry-run) ===\n")
		lrun := loggedRunner(os.Stdout)
		if err := executeRelease(ctx, lrun, os.Stdout, o.repo, c, bug, targets, execPlan{skipTag: o.skipTag, noUpload: o.noUpload, skipBump: o.skipBump, gclientSync: o.gclientSync}); err != nil {
			return err
		}
		fmt.Print("\nrelease steps completed.\n")
	}

	if next, err := nextPatchVersion(version); err == nil {
		fmt.Printf("\nafter release, open next cycle: siso/main.go versionID -> %s\n", next)
	}
	if !o.execute {
		fmt.Print("dry-run: pass -execute to tag + roll (add -skip-tag / -no-upload to narrow it)\n")
	}
	return nil
}
