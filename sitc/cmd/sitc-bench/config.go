// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Config is the persistent harness configuration, one per benchmark host.
type Config struct {
	// ReapiAddress is the kajiya backend, e.g. "localhost:50051".
	ReapiAddress string `json:"reapi_address"`
	// ReapiInstance is the REAPI instance name: "default_instance" for
	// kajiya, or a full "projects/<p>/instances/default_instance" path for
	// prod RBE.
	ReapiInstance string `json:"reapi_instance"`
	// ReapiInsecure uses plaintext gRPC (kajiya). Leave false for TLS
	// backends like prod RBE.
	ReapiInsecure bool `json:"reapi_insecure"`
	// RootDigest is the pinned corpus digest from "sitc push"
	// (format: hash/size_bytes).
	RootDigest string `json:"root_digest"`
	// ChromiumDir is the plain checkout used for the populate build.
	ChromiumDir string `json:"chromium_dir"`
	// ArgsGN is the args.gn template written into every workspace out dir.
	ArgsGN string `json:"args_gn"`
	// Target is the build target, normally "chrome".
	Target string `json:"target"`
	// S4Target is the target for the local-exec scenario, normally "base":
	// small enough that a full local compile stays in minutes.
	S4Target string `json:"s4_target"`
	// BinDir holds the sitc and sitc-vfs binaries under test.
	BinDir string `json:"bin_dir"`
	// SisoBin is the siso binary under test.
	SisoBin string `json:"siso_bin"`
	// WorkDir is the parent for workspaces and results.
	WorkDir string `json:"work_dir"`
	// RepoDir is the build repo, used to stamp the source SHA into results.
	RepoDir string `json:"repo_dir"`
	// BlobCacheDir is sitc's shared blob cache, wiped for cold runs.
	BlobCacheDir string `json:"blob_cache_dir"`
	// DropCaches runs "sysctl -w vm.drop_caches=3" via sudo before cold
	// runs. Needs passwordless sudo.
	DropCaches bool `json:"drop_caches"`
	// RemoteJobs caps siso's concurrent remote steps. It must stay close to
	// the kajiya backend's execution parallelism (384): siso's default
	// derives thousands of jobs from the client core count, which floods a
	// single kajiya with a deep queue and DeadlineExceeded failures.
	RemoteJobs int `json:"remote_jobs"`
	// DaemonPprofAddr is forwarded to the sitc-vfs daemon via clone, so a
	// stalled build can capture the daemon's goroutine dump. Empty disables.
	DaemonPprofAddr string `json:"daemon_pprof_addr"`
	// StallSeconds is how long a build may make no progress before the
	// watchdog captures the daemon dump and aborts the phase. 0 uses the
	// default; negative disables the watchdog.
	StallSeconds int `json:"stall_seconds"`
	// ExtraCloneFlags are appended to every "sitc clone" invocation, for
	// A/B experiments (e.g. "--prefetch_tree=false").
	ExtraCloneFlags []string `json:"extra_clone_flags,omitempty"`
}

func defaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "sitc-bench-config.json"
	}
	return filepath.Join(home, "sitc-bench", "config.json")
}

func loadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w (create it first; see sitc/README.md, \"Benchmarking\")", err)
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if c.Target == "" {
		c.Target = "chrome"
	}
	if c.S4Target == "" {
		c.S4Target = "base"
	}
	if c.RemoteJobs == 0 {
		c.RemoteJobs = 512
	}
	if c.DaemonPprofAddr == "" {
		c.DaemonPprofAddr = "localhost:6161"
	}
	if c.StallSeconds == 0 {
		c.StallSeconds = 180
	}
	if c.BlobCacheDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		c.BlobCacheDir = filepath.Join(home, ".cache", "siso", "cas")
	}
	if c.WorkDir == "" {
		c.WorkDir = filepath.Dir(path)
	}
	if c.RepoDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		c.RepoDir = filepath.Join(home, "src", "build")
	}
	return &c, nil
}

// reapiFlags is the shared flag block. It must be identical for sitc
// clone/push and siso ninja; -project stays unset against kajiya.
func (c *Config) reapiFlags() []string {
	flags := []string{
		"-reapi_address=" + c.ReapiAddress,
		"-reapi_instance=" + c.ReapiInstance,
	}
	if c.ReapiInsecure {
		flags = append(flags, "-reapi_insecure")
	}
	return flags
}

// sisoNinjaFlags returns the extra flags every benchmark siso ninja
// invocation carries: variance reduction, no local fallback, and a remote
// concurrency cap matched to the single-kajiya backend.
func (c *Config) sisoNinjaFlags() []string {
	return append(c.reapiFlags(),
		"-batch", "-strict_remote", fmt.Sprintf("-remote_jobs=%d", c.RemoteJobs))
}

// sisoLocalFlags is the S4 flag set: no reapi at all, so every step
// executes locally through the mount and siso flushes output bytes to
// disk instead of registering digests (the sitc daemon still serves
// sources from its own CAS connection). -batch stays for variance
// reduction.
func (c *Config) sisoLocalFlags() []string {
	return []string{"-batch"}
}
