// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	iofs "io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"go.chromium.org/build/sitc/internal/workspace"
)

// phaseResult is the measurement of one scenario phase.
type phaseResult struct {
	Name    string  `json:"name"`
	WallS   float64 `json:"wall_s"`
	UserS   float64 `json:"user_s"`
	SysS    float64 `json:"sys_s"`
	MaxRSSK int64   `json:"max_rss_kb"`
}

// runSummary is written as summary.json into every results directory.
type runSummary struct {
	Scenario  string            `json:"scenario"`
	Started   time.Time         `json:"started"`
	Meta      map[string]string `json:"meta"`
	Phases    []phaseResult     `json:"phases"`
	TotalWall float64           `json:"total_wall_s"`
}

type runner struct {
	cfg     *Config
	resDir  string
	summary runSummary
}

// phase runs a short command with no stall watchdog.
func (r *runner) phase(name, dir, bin string, args ...string) error {
	return r.runPhase(name, dir, 0, bin, args...)
}

// buildPhase runs a build command under the stall watchdog: if the log makes
// no progress for the configured window, it captures the sitc-vfs goroutine
// dump and aborts the phase instead of wedging until the outer timeout.
func (r *runner) buildPhase(name, dir, bin string, args ...string) error {
	return r.runPhase(name, dir, time.Duration(r.cfg.StallSeconds)*time.Second, bin, args...)
}

// runPhase runs one command in dir, times it, and archives its combined
// output. When stall > 0 a watchdog aborts the phase (after capturing the
// daemon dump) if the log stops advancing for that long.
func (r *runner) runPhase(name, dir string, stall time.Duration, bin string, args ...string) error {
	fmt.Fprintf(os.Stderr, "=== %s: %s %s\n", name, bin, strings.Join(args, " "))
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	logPath := filepath.Join(r.resDir, name+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer logFile.Close()
	cmd.Stdout = io.MultiWriter(logFile, os.Stderr)
	cmd.Stderr = cmd.Stdout

	t0 := time.Now()
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var runErr error
	if stall > 0 {
		runErr = r.awaitOrStall(cmd, logPath, stall, done)
	} else {
		runErr = <-done
	}
	wall := time.Since(t0)

	p := phaseResult{Name: name, WallS: wall.Seconds()}
	if ps := cmd.ProcessState; ps != nil {
		p.UserS = ps.UserTime().Seconds()
		p.SysS = ps.SystemTime().Seconds()
		if ru, ok := ps.SysUsage().(*syscall.Rusage); ok {
			p.MaxRSSK = ru.Maxrss
		}
	}
	r.summary.Phases = append(r.summary.Phases, p)
	fmt.Fprintf(os.Stderr, "=== %s: %.2fs\n", name, wall.Seconds())
	if runErr != nil {
		return fmt.Errorf("%s: %w", name, runErr)
	}
	return nil
}

// awaitOrStall waits for the command, but if its log stops advancing for the
// stall window it captures the daemon dump, kills the command's process
// group, and returns an error. The dump happens before the kill so the
// daemon's deadlock state (siso's pending RegisterFiles calls) is preserved.
func (r *runner) awaitOrStall(cmd *exec.Cmd, logPath string, stall time.Duration, done chan error) error {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	last := ""
	var lastSize int64
	lastChange := time.Now()
	for {
		select {
		case err := <-done:
			return err
		case <-t.C:
			// Any log growth counts as progress, not just step markers:
			// long phases without step lines (scheduling against a
			// high-latency backend) are slow, not deadlocked. A wedged
			// build goes silent and is still caught.
			cur := lastProgress(logPath)
			size := logSize(logPath)
			if cur != last || size != lastSize {
				last, lastSize, lastChange = cur, size, time.Now()
				continue
			}
			if time.Since(lastChange) < stall {
				continue
			}
			fmt.Fprintf(os.Stderr, "!!! build stalled at %q for %v; capturing sitc-vfs dump\n", cur, stall)
			r.captureDaemonDump()
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
			<-done
			return fmt.Errorf("stalled %v with no progress at %q; captured daemon dump", stall, cur)
		}
	}
}

// logSize returns the current size of the log, or 0 if unreadable.
func logSize(logPath string) int64 {
	fi, err := os.Stat(logPath)
	if err != nil {
		return 0
	}
	return fi.Size()
}

var progressRE = regexp.MustCompile(`\[[0-9]+/[0-9]+\]`)

// lastProgress returns the last siso progress marker ([done/total]) in the
// log. It reads only the tail, since the marker is always near the end.
func lastProgress(logPath string) string {
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	const tail = 128 << 10
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	off := int64(0)
	if fi.Size() > tail {
		off = fi.Size() - tail
	}
	buf := make([]byte, fi.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return ""
	}
	m := progressRE.FindAll(buf, -1)
	if len(m) == 0 {
		return ""
	}
	return string(m[len(m)-1])
}

// captureDaemonDump fetches sitc-vfs goroutine profiles into the results dir.
func (r *runner) captureDaemonDump() {
	if r.cfg.DaemonPprofAddr == "" {
		fmt.Fprintln(os.Stderr, "!!! DaemonPprofAddr empty; no daemon dump captured")
		return
	}
	for _, dbg := range []int{2, 1} {
		url := fmt.Sprintf("http://%s/debug/pprof/goroutine?debug=%d", r.cfg.DaemonPprofAddr, dbg)
		out := filepath.Join(r.resDir, fmt.Sprintf("sitcvfs-goroutine-debug%d.txt", dbg))
		if err := fetchTo(url, out); err != nil {
			fmt.Fprintf(os.Stderr, "!!! daemon dump %s: %v\n", url, err)
			continue
		}
		fmt.Fprintf(os.Stderr, "!!! captured %s\n", out)
	}
}

func fetchTo(url, path string) error {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return err
}

// preserveFailureForensics saves the upper layer's python bytecode files into
// the results directory. Torn .pyc reads are the known failure signature, so
// the physical upper files are evidence a failed run must not delete.
func (r *runner) preserveFailureForensics(mount string) {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "forensics: %v (skipped)\n", err)
		return
	}
	ws := workspace.Dir(home, mount)
	upper := filepath.Join(ws, "upper")
	var manifest strings.Builder
	var pycs []string
	_ = filepath.WalkDir(upper, func(p string, d iofs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(d.Name(), ".pyc") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(upper, p)
		if err != nil {
			return nil
		}
		fmt.Fprintf(&manifest, "%12d %s %s\n", info.Size(), info.ModTime().Format(time.RFC3339Nano), rel)
		pycs = append(pycs, rel)
		return nil
	})
	_ = os.WriteFile(filepath.Join(r.resDir, "upper_pyc_manifest.txt"), []byte(manifest.String()), 0644)
	if len(pycs) > 0 {
		tarPath := filepath.Join(r.resDir, "upper_pyc.tar.gz")
		cmd := exec.Command("tar", append([]string{"-C", upper, "-czf", tarPath}, pycs...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "forensics tar: %v: %s\n", err, out)
		}
	}
	fmt.Fprintf(os.Stderr, "!!! preserved failure forensics from %s (%d pyc files)\n", ws, len(pycs))
}

// copyArtifact copies a file into the results directory, ignoring absence.
func (r *runner) copyArtifact(src, name string) {
	in, err := os.Open(src)
	if err != nil {
		fmt.Fprintf(os.Stderr, "artifact %s: %v (skipped)\n", name, err)
		return
	}
	defer in.Close()
	out, err := os.Create(filepath.Join(r.resDir, name))
	if err != nil {
		fmt.Fprintf(os.Stderr, "artifact %s: %v (skipped)\n", name, err)
		return
	}
	defer out.Close()
	_, _ = io.Copy(out, in)
}

func gitSHA(dir string) string {
	if dir == "" {
		return "unknown"
	}
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

// shortSHA returns at most 12 characters of the HEAD SHA, safe when the
// directory is not a git repository (gitSHA returns a short sentinel).
func shortSHA(dir string) string {
	s := gitSHA(dir)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func runScenario(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	configPath := fs.String("config", defaultConfigPath(), "config file")
	scenario := fs.String("scenario", "", "s1 (cold), s2 (warm) or s3 (null build)")
	count := fs.Int("count", 1, "repetitions (one results dir each)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if *scenario != "s1" && *scenario != "s2" && *scenario != "s3" && *scenario != "s4" {
		return fmt.Errorf("unknown scenario %q", *scenario)
	}
	for i := range *count {
		if err := runOnce(cfg, *scenario); err != nil {
			return fmt.Errorf("run %d/%d: %w", i+1, *count, err)
		}
	}
	return nil
}

func runOnce(cfg *Config, scenario string) (retErr error) {
	repoSHA := gitSHA(cfg.RepoDir)
	resDir := filepath.Join(cfg.WorkDir, "results",
		fmt.Sprintf("%s-%s-%s", time.Now().Format("20060102-150405"), scenario, shortSHA(cfg.RepoDir)))
	if err := os.MkdirAll(resDir, 0755); err != nil {
		return err
	}
	// S4 measures the FUSE data path: a local compile of a small target
	// with no reapi in siso at all, so compilers read sources through the
	// mount and outputs flush as real bytes into the upper layer. The blob
	// cache stays warm so network fetches do not add variance.
	target := cfg.Target
	sisoFlags := cfg.sisoNinjaFlags()
	if scenario == "s4" {
		target = cfg.S4Target
		sisoFlags = cfg.sisoLocalFlags()
	}
	r := &runner{cfg: cfg, resDir: resDir}
	r.summary = runSummary{
		Scenario: scenario,
		Started:  time.Now(),
		Meta: map[string]string{
			"reapi_address":  cfg.ReapiAddress,
			"reapi_instance": cfg.ReapiInstance,
			"root_digest":    cfg.RootDigest,
			"target":         target,
			"kernel":         unameR(),
			"repo_sha":       repoSHA,
		},
	}

	wsDir := filepath.Join(cfg.WorkDir, "ws")
	mount := filepath.Join(wsDir, "src")
	sitcBin := filepath.Join(cfg.BinDir, "sitc")

	// Cold runs start with an empty blob cache and cold page cache.
	if scenario == "s1" {
		if err := os.RemoveAll(cfg.BlobCacheDir); err != nil {
			return fmt.Errorf("wipe blob cache: %w", err)
		}
		if cfg.DropCaches {
			if err := r.phase("drop_caches", "", "sudo", "sysctl", "-w", "vm.drop_caches=3"); err != nil {
				return err
			}
		}
	}

	if err := os.MkdirAll(mount, 0755); err != nil {
		return err
	}
	cloneArgs := append([]string{"clone"}, cfg.reapiFlags()...)
	if cfg.DaemonPprofAddr != "" {
		cloneArgs = append(cloneArgs, "--pprof_addr="+cfg.DaemonPprofAddr)
	}
	cloneArgs = append(cloneArgs, cfg.ExtraCloneFlags...)
	// Let the daemon write into the results directory directly. The log then
	// outlives the workspace, so it keeps the shutdown lines and needs no
	// copy before delete.
	cloneArgs = append(cloneArgs, "--log_file="+filepath.Join(r.resDir, "sitc-vfs.log"))
	cloneArgs = append(cloneArgs, "--root_digest="+cfg.RootDigest, mount)
	if err := r.phase("clone", "", sitcBin, cloneArgs...); err != nil {
		return err
	}
	// Artifacts inside the mount are copied in the deferred cleanup, before
	// delete unmounts the workspace, so they survive failed runs too. The
	// daemon log needs no copy: it is written into the results directory.
	outDir := filepath.Join(mount, "out", "bench")
	deleteWS := func() {
		r.copyArtifact(filepath.Join(mount, ".sitc_metrics.json"), "sitc_metrics.json")
		r.copyArtifact(filepath.Join(outDir, "siso_metrics.json"), "siso_metrics.json")
		r.copyArtifact(filepath.Join(outDir, "siso.INFO"), "siso.INFO")
		r.copyArtifact(filepath.Join(outDir, "siso_output"), "siso_output")
		if retErr != nil {
			r.preserveFailureForensics(mount)
		}
		_ = r.phase("delete", "", sitcBin, "delete", mount)
		_ = os.RemoveAll(wsDir)
	}
	defer deleteWS()

	if err := os.MkdirAll(outDir, 0755); err != nil {
		return err
	}
	argsGN, err := os.ReadFile(cfg.ArgsGN)
	if err != nil {
		return fmt.Errorf("read args.gn template: %w", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "args.gn"), argsGN, 0644); err != nil {
		return err
	}
	if err := r.phase("gn_gen", mount, "gn", "gen", "out/bench"); err != nil {
		return err
	}

	endpoint, err := os.ReadFile(filepath.Join(mount, ".sitc_endpoint"))
	if err != nil {
		return fmt.Errorf("read endpoint file: %w", err)
	}
	ninjaArgs := append([]string{"ninja", "-C", "out/bench"}, sisoFlags...)
	ninjaArgs = append(ninjaArgs, "--cartfs_endpoint="+strings.TrimSpace(string(endpoint)), target)

	if err := r.buildPhase("build", mount, cfg.SisoBin, ninjaArgs...); err != nil {
		return err
	}
	if scenario == "s3" {
		// The measured phase is the null build on top of the warm one.
		if err := r.buildPhase("null_build", mount, cfg.SisoBin, ninjaArgs...); err != nil {
			return err
		}
	}

	for _, p := range r.summary.Phases {
		r.summary.TotalWall += p.WallS
	}
	raw, err := json.MarshalIndent(r.summary, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(resDir, "summary.json"), raw, 0644); err != nil {
		return err
	}
	fmt.Printf("results: %s\n", resDir)
	return nil
}

func unameR() string {
	out, err := exec.Command("uname", "-r").Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

// runSetup validates the harness preconditions without touching anything.
func runSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	configPath := fs.String("config", defaultConfigPath(), "config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	ok := true
	check := func(name string, err error) {
		if err != nil {
			fmt.Printf("FAIL %-18s %v\n", name, err)
			ok = false
			return
		}
		fmt.Printf("ok   %s\n", name)
	}

	conn, err := net.DialTimeout("tcp", cfg.ReapiAddress, 5*time.Second)
	if err == nil {
		conn.Close()
	}
	check("backend reachable", err)
	_, err = os.Stat(filepath.Join(cfg.BinDir, "sitc"))
	check("sitc binary", err)
	_, err = os.Stat(filepath.Join(cfg.BinDir, "sitc-vfs"))
	check("sitc-vfs binary", err)
	_, err = os.Stat(cfg.SisoBin)
	check("siso binary", err)
	_, err = os.Stat(cfg.ArgsGN)
	check("args.gn template", err)
	_, err = os.Stat("/dev/fuse")
	check("/dev/fuse", err)
	if cfg.RootDigest == "" {
		check("root_digest pinned", fmt.Errorf("empty (run sitc push and record the digest)"))
	} else {
		check("root_digest pinned", nil)
	}
	if !ok {
		return fmt.Errorf("preconditions not met")
	}
	return nil
}
