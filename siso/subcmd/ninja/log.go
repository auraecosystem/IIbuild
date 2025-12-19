// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninja

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	log "github.com/golang/glog"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/o11y/clog"
)

type logWriters struct {
	failureSummaryWriter io.Writer
	failedCommandsWriter io.Writer
	outputLogWriter      io.Writer
	explainWriter        io.Writer
	localexecLogWriter   io.Writer
	metricsJSONWriter    io.Writer
}

// File name of siso metadata file.
// This file is read by ninjalog_uploader.py, in order to populate metadata.
const sisoMetadataFilename = "siso_metadata.json"

// SisoMetadata contains metadata that is populated directly by siso.
type SisoMetadata struct {
	// SisoVersion is the SemVer of siso.
	SisoVersion string `json:"siso_version"`
	// StartTime is the time that the ninja build started.
	StartTime time.Time `json:"start_time"`
	// BuildID is the Ninja build ID used for analytics and identification.
	BuildID string `json:"build_id"`
	// Targets of the build.
	Targets []string `json:"targets,omitempty"`
	// MetricsLabels are arbitrary labels for the build.
	MetricsLabels map[string]string `json:"metrics_labels,omitempty"`
}

type cleanupFunc func(*error)

func (c *Command) initLogWriters(ctx context.Context, buildPath *build.Path) (logWriters, cleanupFunc, error) {
	var writers logWriters
	var dones []cleanupFunc
	var err error
	var done cleanupFunc

	writers.failureSummaryWriter, done, err = logWriter(ctx, c.failureSummaryFile, c.logDir)
	if err != nil {
		return writers, nil, err
	}
	dones = append(dones, done)
	dones = append(dones, func(errp *error) {
		if writers.failureSummaryWriter != nil && *errp != nil {
			fmt.Fprintf(writers.failureSummaryWriter, "error: %v\n", *errp)
		}
	})

	writers.failedCommandsWriter, done, err = logWriter(ctx, c.failedCommandsFile, c.logDir)
	if err != nil {
		return writers, nil, err
	}
	dones = append(dones, done)
	newline := "\n"
	if runtime.GOOS != "windows" {
		if f, ok := writers.failedCommandsWriter.(*os.File); ok {
			err = f.Chmod(0755)
			if err != nil {
				return writers, nil, err
			}
		}
		fmt.Fprintf(writers.failedCommandsWriter, "#!/bin/sh\n")
		fmt.Fprintf(writers.failedCommandsWriter, "set -ve\n")
	} else {
		newline = "\r\n"
	}
	fmt.Fprintf(writers.failedCommandsWriter, "cd %s%s", filepath.Join(buildPath.ExecRoot, buildPath.Dir), newline)
	// TODO: for reproxy mode, may need to run reproxy for rewrapper commands.

	writers.outputLogWriter, done, err = logWriter(ctx, c.outputLogFile, c.logDir)
	if err != nil {
		return writers, nil, err
	}
	dones = append(dones, done)

	writers.explainWriter, done, err = logWriter(ctx, c.explainFile, c.logDir)
	if err != nil {
		return writers, nil, err
	}
	dones = append(dones, done)
	if c.debugMode.Explain {
		if writers.explainWriter == nil {
			writers.explainWriter = newExplainWriter(os.Stderr, "")
		} else {
			writers.explainWriter = io.MultiWriter(newExplainWriter(os.Stderr, filepath.Join(c.dir, c.explainFile)), writers.explainWriter)
		}
	}

	writers.localexecLogWriter, done, err = logWriter(ctx, c.localexecLogFile, c.logDir)
	if err != nil {
		return writers, nil, err
	}
	dones = append(dones, done)

	writers.metricsJSONWriter, done, err = logWriter(ctx, c.metricsJSON, c.logDir)
	if err != nil {
		return writers, nil, err
	}
	dones = append(dones, done)

	return writers, func(err *error) {
		for i := len(dones) - 1; i >= 0; i-- {
			dones[i](err)
		}
	}, nil
}

func (c *Command) initLogDir(ctx context.Context) error {
	if !filepath.IsAbs(c.logDir) {
		logDir, err := filepath.Abs(c.logDir)
		if err != nil {
			return fmt.Errorf("abspath for log dir: %w", err)
		}
		c.logDir = logDir
	}
	err := os.MkdirAll(c.logDir, 0755)
	if err != nil {
		return err
	}
	return c.logSymlink(ctx)
}

// glogFilename returns filename of glog logfile. i.e. siso.INFO.
func glogFilename(logDir string) string {
	logFilename := "siso.INFO"
	if runtime.GOOS == "windows" {
		logFilename = "siso.exe.INFO"
	}
	return filepath.Join(logDir, logFilename)
}

func rotateFiles(ctx context.Context, fname string) {
	ext := filepath.Ext(fname)
	fnameBase := strings.TrimSuffix(fname, ext)

	oldestFilename := fmt.Sprintf("%s.9%s", fnameBase, ext)
	fi, err := os.Lstat(oldestFilename)
	if err == nil && fi.Mode().Type() == fs.ModeSymlink {
		target, err := os.Readlink(oldestFilename)
		if err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(oldestFilename), target)
			}
			err = os.Remove(target)
			clog.Infof(ctx, "remove oldest log %s: %v", target, err)
		}
	}
	// oldestFilename itself will be replaced with <base>.8<ext>.
	for i := 8; i >= 0; i-- {
		err := os.Rename(
			fmt.Sprintf("%s.%d%s", fnameBase, i, ext),
			fmt.Sprintf("%s.%d%s", fnameBase, i+1, ext))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			clog.Warningf(ctx, "rotate %s %d->%d failed: %v", fname, i, i+1, err)
		}
	}
	err = os.Rename(fname, fmt.Sprintf("%s.0%s", fnameBase, ext))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		clog.Warningf(ctx, "rotate %s ->0 failed: %v", fname, err)
	}
}

func (c *Command) logSymlink(ctx context.Context) error {
	logFilename := glogFilename(c.logDir)
	rotateFiles(ctx, logFilename)
	logfiles, err := log.Names("INFO")
	if err != nil {
		return fmt.Errorf("failed to get glog INFO level log files: %w", err)
	}
	if len(logfiles) == 0 {
		return fmt.Errorf("no glog INFO level log files")
	}
	err = os.Symlink(logfiles[0], logFilename)
	if err != nil {
		clog.Warningf(ctx, "failed to create %s: %v", logFilename, err)
		// On Windows, it failed to create symlink.
		// just same filename in *.redirected file.
		err = os.WriteFile(logFilename+".redirected", []byte(logfiles[0]), 0644)
		if err != nil {
			clog.Warningf(ctx, "failed to write %s.redirected: %v", logFilename, err)
		}
		c.sisoInfoLog = logfiles[0]
		return nil
	}
	clog.Infof(ctx, "logfile: %q", logfiles)
	c.sisoInfoLog = filepath.Base(logFilename)
	return nil
}

// logFilename returns siso's log filename relative to startDir, or absolute path.
func logFilename(fname, startDir, logDir string) string {
	if fname == "" {
		return ""
	}
	if !filepath.IsAbs(fname) {
		fname = filepath.Join(logDir, fname)
	}
	if startDir == "" {
		return fname
	}
	rel, err := filepath.Rel(startDir, fname)
	if err != nil || !filepath.IsLocal(rel) {
		return fname
	}
	return "." + string(os.PathSeparator) + rel
}

func logWriter(ctx context.Context, fname, logDir string) (io.Writer, func(errp *error), error) {
	fname = logFilename(fname, "", logDir)
	if fname == "" {
		return nil, func(*error) {}, nil
	}
	rotateFiles(ctx, fname)
	f, err := os.Create(fname)
	if err != nil {
		return nil, func(*error) {}, err
	}
	return f, func(errp *error) {
		clog.Infof(ctx, "close %s", fname)
		cerr := f.Close()
		if *errp == nil {
			*errp = cerr
		}
	}, nil
}

func setupCrashOutput(ctx context.Context, logDir string) (func(), error) {
	fname := logFilename("siso_crash", "", logDir)
	rotateFiles(ctx, fname)
	crashFile, err := os.Create(fname)
	if err != nil {
		return nil, err
	}
	err = debug.SetCrashOutput(crashFile, debug.CrashOptions{})
	if err != nil {
		return nil, err
	}
	return func() { debug.SetCrashOutput(nil, debug.CrashOptions{}) }, crashFile.Close()
}

func (c *Command) writeSisoMetadata(metricsLabels map[string]string, targets []string) error {
	sisoMetadata := SisoMetadata{
		SisoVersion:   c.version,
		StartTime:     c.started,
		BuildID:       c.buildID,
		Targets:       targets,
		MetricsLabels: metricsLabels,
	}
	j, err := json.Marshal(sisoMetadata)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.logDir, sisoMetadataFilename), j, 0644)
}

func (c *Command) setupFSIgnore(ctx context.Context, execRoot string) {
	if c.logDir == "." || c.logDir == filepath.Join(execRoot, c.dir) {
		cwd := filepath.Join(execRoot, c.dir)
		// ignore siso files not to be captured by ReadDir
		// (e.g. scandeps for -I.)
		clog.Infof(ctx, "ignore siso files in %s", cwd)
		c.fsopt.Ignore = func(ctx context.Context, fname string) bool {
			dir, base := filepath.Split(fname)
			// allow siso prefix in other dir.
			// e.g. siso.gni exists in build/config/siso.
			if filepath.Clean(dir) != cwd {
				return false
			}
			if strings.HasPrefix(base, ".siso_") {
				return true
			}
			if strings.HasPrefix(base, "siso.") {
				return true
			}
			if strings.HasPrefix(base, "siso_") {
				return true
			}
			if base == ".ninja_log" {
				return true
			}
			return false
		}
	} else {
		// expect logDir is out of exec root.
		clog.Infof(ctx, "ignore .ninja_log")
		ninjaLogFname := filepath.Join(execRoot, c.dir, ".ninja_log")
		c.fsopt.Ignore = func(ctx context.Context, fname string) bool {
			return fname == ninjaLogFname
		}
	}
}

func recordFailedTargets(ctx context.Context, failedTargetsFilename, failedCommandsFile, logDir string, targets []string, err error) {
	if err != nil {
		// Even when batch mode, it records failed targets.
		// It will be read by Chromium recipe.
		var errBuild buildError
		if !errors.As(err, &errBuild) {
			return
		}
		var stepError build.StepError
		if !errors.As(errBuild.err, &stepError) {
			rerr := os.Remove(logFilename(failedCommandsFile, "", logDir))
			if rerr != nil {
				clog.Warningf(ctx, "failed to remove failed command file: %v", rerr)
			}
			return
		}
		// store failed targets only when build steps failed.
		// i.e., don't store with error like context canceled, etc.
		clog.Infof(ctx, "record failed targets: %q", stepError.Target)
		serr := saveTargets(failedTargetsFilename, targets, []string{stepError.Target})
		if serr != nil {
			clog.Warningf(ctx, "failed to save failed targets: %v", serr)
			return
		}
	} else {
		rerr := os.Remove(logFilename(failedCommandsFile, "", logDir))
		if rerr != nil {
			clog.Warningf(ctx, "failed to remove failed command file: %v", rerr)
		}
	}
}
