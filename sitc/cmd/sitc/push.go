// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"go.chromium.org/build/hashigo/digest"
	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/blob"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/o11y/iometrics"
	"go.chromium.org/build/siso/path"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// pushSkipDir reports whether the push walk skips directory p. It skips
// build output directories and any ".git"/".repo" directory, except .git
// directories listed in keepGitDirs (e.g. "third_party/angle/.git"):
// build actions like ANGLE's commit_id.py read them, so the workspace
// must serve them to generate the same output as a real checkout.
// For "out", only the top-level build output directories are skipped
// (e.g. "out" or "src/out") to preserve nested "out" directories inside
// the source tree (e.g. third_party/node/node_modules/fast-glob/out).
func pushSkipDir(p, name string, keepGitDirs map[string]bool) bool {
	if name == ".git" && keepGitDirs[p] {
		return false
	}
	return name == ".git" || name == ".repo" || p == "out" || p == "src/out"
}

func runPushSubcommand() {
	pushCmd := flag.NewFlagSet("push", flag.ExitOnError)
	var targetRoot = "."
	var specDir = "src"
	var projectID string
	var credentialHelper = cred.DefaultCredentialHelper()
	var reapiOpt reapi.Option
	var hfsOpt hashfs.Option
	var keepGit = ""
	var synthGit = "third_party/angle"

	pushCmd.StringVar(&targetRoot, "root", ".", "local checkout directory to capture and push (defaults to current directory)")
	pushCmd.StringVar(&specDir, "dir", "src", "custom workspace directory path to write inside the generated workspace spec JSON")
	pushCmd.StringVar(&keepGit, "keep_git", keepGit, "comma-separated checkout-relative repo paths whose full .git directory is included in the workspace; empty keeps none")
	pushCmd.StringVar(&synthGit, "synth_git", synthGit, "comma-separated checkout-relative repo paths that get a minimal synthetic .git in the workspace, so build actions reading commit metadata (e.g. ANGLE's commit_id.py) produce the same output as on a real checkout; empty synthesizes none")
	pushCmd.StringVar(&projectID, "project", os.Getenv("SISO_PROJECT"), "cloud project ID. can be set by $SISO_PROJECT")
	pushCmd.StringVar(&credentialHelper, "credential_helper", credentialHelper, "Siso credential helper (ADC or path)")

	hfsOpt.RegisterFlags(pushCmd)
	reapiOpt.RegisterFlags(pushCmd, nil)

	err := pushCmd.Parse(os.Args[2:])
	if err != nil {
		log.Fatalf("Push: Failed to parse flags: %v", err)
	}

	keepGitDirs := make(map[string]bool)
	for p := range strings.SplitSeq(keepGit, ",") {
		if p = strings.TrimSpace(p); p != "" {
			keepGitDirs[p+"/.git"] = true
		}
	}

	_ = reapiOpt.UpdateProjectID(projectID)
	// UploadAll is serial by default; a whole-corpus push against a
	// high-RTT backend needs parallel upload RPCs.
	reapiOpt.UploadConcurrency = max(32, runtime.GOMAXPROCS(0)*4)

	ctx := context.Background()
	absTargetDir, err := filepath.Abs(targetRoot)
	if err != nil {
		log.Fatalf("Push: Failed to resolve absolute target path: %v", err)
	}
	log.Printf("Push: Target directory: %s", absTargetDir)

	// hashfs.New already loads StateFile (if present) and starts the
	// asynchronous state ingestion; WaitReady joins it.
	if _, err := os.Stat(hfsOpt.StateFile); err == nil {
		log.Printf("Push: Loading Siso FS state from %s...", hfsOpt.StateFile)
	} else {
		log.Println("Push: No .siso_fs_state found, full dynamic disk hashing fallback enabled.")
	}
	hfs, err := hashfs.New(ctx, hfsOpt)
	if err != nil {
		log.Fatalf("Push: Failed to initialize HashFS: %v", err)
	}
	log.Println("Push: Waiting for hashfs ready")
	if err := hfs.WaitReady(ctx); err != nil {
		log.Fatalf("Push: hashfs not ready: %v", err)
	}

	fsys := hfs.FileSystem(ctx, absTargetDir)
	var files []path.Path

	log.Println("Push: Walking filesystem to collect files and symlinks...")
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}

		if d.IsDir() && pushSkipDir(p, d.Name(), keepGitDirs) {
			log.Printf("Push: Skipping excluded directory: %s", p)
			return fs.SkipDir
		}

		if !d.IsDir() {
			files = append(files, path.Path(p))
		}
		return nil
	})
	if err != nil {
		log.Fatalf("Push: Failed to walk directory via hashfs: %v", err)
	}
	log.Printf("Push: Scanned checkout, found %d files/symlinks to process.", len(files))

	log.Printf("Push: Resolving digests in parallel for %d files...", len(files))
	entries, err := hfs.Entries(ctx, absTargetDir, files)
	if err != nil {
		log.Fatalf("Push: Failed to resolve hashfs entries: %v", err)
	}

	log.Println("Push: All file digests successfully resolved!")

	for p := range strings.SplitSeq(synthGit, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if keepGitDirs[p+"/.git"] {
			log.Printf("Push: %s listed in both -keep_git and -synth_git, keeping the full .git", p)
			continue
		}
		synthEntries, err := synthGitEntries(absTargetDir, p)
		if err != nil {
			log.Fatalf("Push: Failed to synthesize .git for %s: %v", p, err)
		}
		log.Printf("Push: Synthesized .git for %s (%d files)", p, len(synthEntries))
		entries = append(entries, synthEntries...)
	}

	store := blob.NewStore()
	mt := merkletree.New(digest.SHA256, store)
	for _, entry := range entries {
		err := mt.Set(entry)
		if err != nil {
			log.Fatalf("Push: Failed to populate merkletree: %v", err)
		}
	}

	log.Println("Push: Compiling Merkle Tree...")
	rootDigest, err := mt.Build(ctx)
	if err != nil {
		log.Fatalf("Push: Failed to build Merkle Tree: %v", err)
	}
	log.Printf("Push: Merkle Tree built successfully! Root Digest: %s", rootDigest)

	log.Printf("Push: Connecting to RBE API: %s (Instance: %s)...", reapiOpt.Address, reapiOpt.Instance)
	// Mirrors sitc-vfs: an insecure or mTLS backend needs no credential
	// helper, so a local Kajiya works without Google credentials.
	var credential cred.Cred
	if reapiOpt.NeedCred() {
		log.Printf("Push: Initializing credentials using helper: %s", credentialHelper)
		credOpts := cred.AuthOpts(credentialHelper)
		c, err := cred.New(ctx, "https://"+reapiOpt.Address, credOpts)
		if err != nil {
			log.Fatalf("Push: Failed to create credentials: %v", err)
		}
		if err := c.Wait(); err != nil {
			log.Fatalf("Push: Failed to initialize credentials: %v", err)
		}
		credential = c
	} else {
		log.Println("Push: Insecure/mTLS mode, bypassing credential helper.")
	}

	reapiClient, err := reapi.New(ctx, credential, reapiOpt)
	if err != nil {
		log.Fatalf("Push: Failed to connect to RBE CAS: %v", err)
	}

	log.Println("Push: Initializing REAPI client connection pool...")
	if err := reapiClient.Init(ctx); err != nil {
		log.Fatalf("Push: Failed to initialize REAPI client: %v", err)
	}

	log.Println("Push: Uploading all missing files and Directory protos to RBE-CAS...")
	// UploadAll gives no feedback until it returns; report client I/O
	// stats periodically so long pushes show progress and throughput.
	uploadStart := time.Now()
	progressDone := make(chan struct{})
	go func() {
		const interval = 5 * time.Second
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		var last iometrics.Stats
		for {
			select {
			case <-progressDone:
				return
			case <-ticker.C:
				s := reapiClient.IOMetrics().Stats()
				log.Printf("Push: ... %d RPCs, uploaded %d blobs (%.1f MiB total, %.1f MiB/s now), %d errors",
					s.Ops, s.WOps, float64(s.WBytes)/(1<<20),
					float64(s.WBytes-last.WBytes)/interval.Seconds()/(1<<20),
					s.OpsErrs+s.WErrs)
				last = s
			}
		}
	}()
	numUploaded, err := reapiClient.UploadAll(ctx, store)
	close(progressDone)
	if err != nil {
		log.Fatalf("Push: Failed to upload Merkle tree to RBE-CAS: %v", err)
	}
	stats := reapiClient.IOMetrics().Stats()
	dur := time.Since(uploadStart)
	log.Printf("Push: Upload complete! Concurrently uploaded %d missing blobs (%.1f MiB in %v, %.1f MiB/s) to remote RBE-CAS.",
		numUploaded, float64(stats.WBytes)/(1<<20), dur.Round(time.Second),
		float64(stats.WBytes)/dur.Seconds()/(1<<20))

	spec := map[string]string{
		"tree": rootDigest.String(),
		"dir":  specDir,
	}
	specBytes, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		log.Fatalf("Push: Failed to marshal workspace spec: %v", err)
	}

	log.Println("Push: Workspace Spec generated successfully:")
	fmt.Println(string(specBytes))
}
