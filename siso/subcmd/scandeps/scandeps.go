// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package scandeps is scandeps subcommand for debugging scandeps.
package scandeps

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/subcommands"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/buildconfig"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/scandeps"
	"go.chromium.org/build/siso/toolsupport/gccutil"
	"go.chromium.org/build/siso/toolsupport/msvcutil"
	"go.chromium.org/build/siso/toolsupport/shutil"
)

const usage = `run scandeps

 $ siso scandeps -C <dir> -req '<json scandeps request>'
 $ siso scandeps -C <dir> <build target name>

<json scandeps request> can be found in siso.INFO log
for "scandeps failed Request". you can copy-and-paste
the json string from the log.
Or you can manually construct json string of
infra/build/siso/scandeps.Request.
`

// Cmd returns the Command for the `scandeps` subcommand provided by this package.
func Cmd() *Command {
	return &Command{}
}

func (*Command) Name() string {
	return "scandeps"
}

func (*Command) Synopsis() string {
	return "run scandeps"
}

func (*Command) Usage() string {
	return usage
}

// Command implements scandeps subcommand.
type Command struct {
	dir           string
	stateDir      string
	reqJSONString string
	targetName    string
}

func (c *Command) SetFlags(flagSet *flag.FlagSet) {
	flagSet.StringVar(&c.dir, "C", ".", "ninja running directory to find .siso_config and .siso_filegroup for input_deps in state dir")
	flagSet.StringVar(&c.stateDir, "state_dir", ".", "state directory (relative to -C)")
	flagSet.StringVar(&c.reqJSONString, "req", "", "json format of scandeps request")
}

func (c *Command) absBuildDir(execRoot string) string {
	if filepath.IsAbs(c.dir) {
		return c.dir
	}
	return filepath.Join(execRoot, c.dir)
}

func (c *Command) Execute(ctx context.Context, flagSet *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	if c.reqJSONString == "" && len(flagSet.Args()) > 0 {
		c.targetName = flagSet.Args()[0]
	}
	err := c.run(ctx)
	if err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			fmt.Fprintf(os.Stderr, "%v\n%s", err, usage)
			return subcommands.ExitUsageError
		default:
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return subcommands.ExitFailure
		}
	}
	return subcommands.ExitSuccess
}

func (c *Command) run(ctx context.Context) error {
	execRoot, err := os.Getwd()
	if err != nil {
		return err
	}

	if c.reqJSONString != "" {
		req := scandeps.Request{}
		err := json.Unmarshal([]byte(c.reqJSONString), &req)
		if err != nil {
			return err
		}
		return c.scanWithRequest(ctx, execRoot, req)
	}
	if c.targetName != "" {
		req, err := c.createRequestFromTarget(ctx, execRoot)
		if err != nil {
			return err
		}
		return c.scanWithRequest(ctx, execRoot, req)
	}
	return fmt.Errorf("missing req or target: %w", flag.ErrHelp)
}

func (c *Command) createRequestFromTarget(ctx context.Context, execRoot string) (scandeps.Request, error) {
	buildDirFromExecRoot := c.dir
	if err := os.Chdir(buildDirFromExecRoot); err != nil {
		return scandeps.Request{}, fmt.Errorf("failed to change directory to %s: %w", buildDirFromExecRoot, err)
	}
	defer os.Chdir(execRoot)

	buildNinjaPath := "build.ninja"
	pathCtx := build.NewPath(execRoot, buildDirFromExecRoot)

	nstate, err := ninjabuild.Load(ctx, buildNinjaPath, pathCtx)
	if err != nil {
		return scandeps.Request{}, fmt.Errorf("failed to load %s: %w", buildNinjaPath, err)
	}

	node, ok := nstate.LookupNodeByPath(c.targetName)
	if !ok {
		return scandeps.Request{}, fmt.Errorf("target %q not found in %s", c.targetName, buildNinjaPath)
	}
	edge, ok := node.InEdge()
	if !ok {
		return scandeps.Request{}, fmt.Errorf("target %q is a source file or has no build edge", c.targetName)
	}

	cmdLineStr := edge.Binding("command")
	if cmdLineStr == "" {
		return scandeps.Request{}, fmt.Errorf("no command found for target %q", c.targetName)
	}

	cmdLine, err := shutil.Split(cmdLineStr)
	if err != nil {
		return scandeps.Request{}, fmt.Errorf("failed to split command line: %q: %w", cmdLineStr, err)
	}

	if len(cmdLine) == 0 {
		return scandeps.Request{}, fmt.Errorf("empty command line for target %q", c.targetName)
	}

	compiler := filepath.Base(cmdLine[0])
	fsys := os.DirFS(".")

	rebaseToExecRoot := func(pathFromBuildDir string) string {
		if pathFromBuildDir == "" {
			return ""
		}
		absolutePath := filepath.Join(buildDirFromExecRoot, pathFromBuildDir)
		if !filepath.IsAbs(buildDirFromExecRoot) {
			absolutePath = filepath.Join(execRoot, buildDirFromExecRoot, pathFromBuildDir)
		}
		pathFromExecRoot, err := filepath.Rel(execRoot, absolutePath)
		if err != nil {
			return filepath.Clean(filepath.Join(buildDirFromExecRoot, pathFromBuildDir))
		}
		return pathFromExecRoot
	}
	rebaseAllToExecRoot := func(pathsFromBuildDir []string) []string {
		if pathsFromBuildDir == nil {
			return nil
		}
		pathsFromExecRoot := make([]string, len(pathsFromBuildDir))
		for i, p := range pathsFromBuildDir {
			pathsFromExecRoot[i] = rebaseToExecRoot(p)
		}
		return pathsFromExecRoot
	}

	req := scandeps.Request{}
	timeout := 2 * time.Minute
	stepConfig, err := loadStepConfig(filepath.Join(c.absBuildDir(execRoot), c.stateDir))
	if err != nil {
		clog.Warningf(ctx, "failed to load step config: %v", err)
	} else {
		rule, ok := stepConfig.Lookup(ctx, pathCtx, edge)
		if ok && rule.Timeout != "" {
			d, err := time.ParseDuration(rule.Timeout)
			if err == nil {
				timeout = d
			}
		}
	}

	switch {
	case strings.Contains(compiler, "clang-cl"):
		p, err := msvcutil.ExtractScanDepsParams(ctx, cmdLine, nil, fsys)
		if err != nil {
			return scandeps.Request{}, fmt.Errorf("failed to extract msvc scandeps params for target %q: %w", c.targetName, err)
		}
		req.Sources = rebaseAllToExecRoot(p.Sources)
		req.Includes = rebaseAllToExecRoot(p.Includes)
		req.Dirs = rebaseAllToExecRoot(p.Dirs)
		req.QuoteDirs = rebaseAllToExecRoot(p.QuoteDirs)
		req.Frameworks = rebaseAllToExecRoot(p.Frameworks)
		req.Sysroots = rebaseAllToExecRoot(p.Sysroots)
		req.Defines = p.Defines
		req.Timeout = timeout
	case strings.Contains(compiler, "clang"), strings.Contains(compiler, "gcc"):
		p, err := gccutil.ExtractScanDepsParams(ctx, cmdLine, nil, fsys)
		if err != nil {
			return scandeps.Request{}, fmt.Errorf("failed to extract gcc scandeps params for target %q: %w", c.targetName, err)
		}
		req.Sources = rebaseAllToExecRoot(p.Sources)
		req.Includes = rebaseAllToExecRoot(p.Includes)
		req.Dirs = rebaseAllToExecRoot(p.Dirs)
		req.QuoteDirs = rebaseAllToExecRoot(p.QuoteDirs)
		req.Frameworks = rebaseAllToExecRoot(p.Frameworks)
		req.Sysroots = rebaseAllToExecRoot(p.Sysroots)
		req.Defines = p.Defines
		req.Timeout = timeout
	default:
		return scandeps.Request{}, fmt.Errorf("unsupported compiler %q for target %q", compiler, c.targetName)
	}

	return req, nil
}

func (c *Command) scanWithRequest(ctx context.Context, execRoot string, req scandeps.Request) error {
	buf, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return err
	}
	fmt.Printf("request=%s\n", buf)
	inputDeps, err := loadInputDeps(filepath.Join(c.absBuildDir(execRoot), c.stateDir))
	if err != nil {
		return err
	}
	clog.Infof(ctx, "input_deps=%q\n", inputDeps)

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		return err
	}

	s := scandeps.New(hashFS, inputDeps, nil)

	result, err := s.Scan(ctx, execRoot, req)
	if err != nil {
		return err
	}
	for _, r := range result {
		fmt.Println(r)
	}
	return nil
}

func loadInputDeps(stateDir string) (map[string][]string, error) {
	sc, err := loadStepConfig(stateDir)
	if err != nil {
		return nil, err
	}
	return sc.InputDeps, nil
}

func loadStepConfig(stateDir string) (*ninjabuild.StepConfig, error) {
	buf, err := os.ReadFile(filepath.Join(stateDir, ".siso_config"))
	if err != nil {
		return nil, err
	}
	var stepConfig ninjabuild.StepConfig
	err = json.Unmarshal(buf, &stepConfig)
	if err != nil {
		return nil, fmt.Errorf("load %s/.siso_config: %w", stateDir, err)
	}
	if stepConfig.InputDeps == nil {
		stepConfig.InputDeps = make(map[string][]string)
	}

	buf, err = os.ReadFile(filepath.Join(stateDir, ".siso_filegroups"))
	if err != nil {
		return nil, fmt.Errorf("load %s/.filegroups: %w", stateDir, err)
	}
	var filegroups buildconfig.Filegroups
	err = json.Unmarshal(buf, &filegroups)
	if err != nil {
		return nil, fmt.Errorf("load %s/.filegroups: %w", stateDir, err)
	}
	maps.Copy(stepConfig.InputDeps, filegroups.Filegroups)
	return &stepConfig, nil
}
