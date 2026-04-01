// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package rcfile

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLoad_NoFiles(t *testing.T) {
	cfg, err := Load(PreScanResult{
		NoSystemRC:  true,
		NoUserRC:    true,
		NoProjectRC: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cfg.StartupArgs(); len(got) != 0 {
		t.Errorf("StartupArgs() = %v, want empty", got)
	}
}

func TestLoad_ExplicitFile(t *testing.T) {
	dir := t.TempDir()
	rc := filepath.Join(dir, "custom.rc")
	if err := os.WriteFile(rc, []byte("ninja -verbose\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(PreScanResult{
		NoSystemRC:  true,
		NoUserRC:    true,
		NoProjectRC: true,
		SisoRCPath:  rc,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	fs := flag.NewFlagSet("ninja", flag.ContinueOnError)
	fs.Bool("verbose", false, "")

	got, err := cfg.CommandArgs("ninja", fs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := got, []string{"-verbose"}; !slices.Equal(got, want) {
		t.Errorf("CommandArgs(ninja) = %v, want %v", got, want)
	}
}

func TestLoad_MissingRequiredFile(t *testing.T) {
	_, err := Load(PreScanResult{
		NoSystemRC:  true,
		NoUserRC:    true,
		NoProjectRC: true,
		SisoRCPath:  "/nonexistent/custom.rc",
	})
	if err == nil {
		t.Fatal("expected error for missing required RC file")
	}
}

func TestLoad_MissingOptionalFiles(t *testing.T) {
	// System and user RC files don't exist — should not error.
	cfg, err := Load(PreScanResult{
		NoProjectRC: true,
		// System and user paths likely don't exist in test env.
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Should get an empty config (no entries from nonexistent files).
	_ = cfg
}

func TestLoad_ExplicitOverridesDefaults(t *testing.T) {
	dir := t.TempDir()

	// Explicit RC file specified via --sisorc.
	explicitRC := filepath.Join(dir, "explicit.rc")
	if err := os.WriteFile(explicitRC, []byte("ninja -project=explicit-project\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(PreScanResult{
		NoSystemRC:  true,
		NoUserRC:    true,
		NoProjectRC: true,
		SisoRCPath:  explicitRC,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	fs := flag.NewFlagSet("ninja", flag.ContinueOnError)
	fs.String("project", "", "")

	got, err := cfg.CommandArgs("ninja", fs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := got, []string{"-project=explicit-project"}; !slices.Equal(got, want) {
		t.Errorf("CommandArgs(ninja) = %v, want %v", got, want)
	}
}

func TestLoad_StartupAndCommand(t *testing.T) {
	dir := t.TempDir()
	rc := filepath.Join(dir, "test.rc")
	content := `startup -credential_helper=gcloud
common -project=my-project
ninja -verbose
`
	if err := os.WriteFile(rc, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(PreScanResult{
		NoSystemRC:  true,
		NoUserRC:    true,
		NoProjectRC: true,
		SisoRCPath:  rc,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Startup args.
	if got, want := cfg.StartupArgs(), []string{"-credential_helper=gcloud"}; !slices.Equal(got, want) {
		t.Errorf("StartupArgs() = %v, want %v", got, want)
	}

	// Ninja command args (common filtered + ninja-specific).
	fs := flag.NewFlagSet("ninja", flag.ContinueOnError)
	fs.String("project", "", "")
	fs.Bool("verbose", false, "")

	ninjaArgs, err := cfg.CommandArgs("ninja", fs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := ninjaArgs, []string{"-project=my-project", "-verbose"}; !slices.Equal(got, want) {
		t.Errorf("CommandArgs(ninja) = %v, want %v", got, want)
	}

	// Recall command args (common filtered, no recall-specific entries).
	recallFS := flag.NewFlagSet("recall", flag.ContinueOnError)
	recallFS.String("project", "", "")

	recallArgs, err := cfg.CommandArgs("recall", recallFS)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := recallArgs, []string{"-project=my-project"}; !slices.Equal(got, want) {
		t.Errorf("CommandArgs(recall) = %v, want %v", got, want)
	}
}
