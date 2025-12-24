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

func (c *Command) Execute(ctx context.Context, flagSet *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	if c.reqJSONString == "" && len(flagSet.Args()) > 0 {
		c.targetName = flagSet.Args()[0]
	}

	err := c.run(ctx)
	if err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			fmt.Fprintf(os.Stderr, "%v\n%s\n", err, usage)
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
		req, err := c.createRequestFromTarget(ctx)
		if err != nil {
			return err
		}
		return c.scanWithRequest(ctx, execRoot, req)
	}
	return fmt.Errorf("missing req or target: %w", flag.ErrHelp)
}

func (c *Command) createRequestFromTarget(ctx context.Context) (scandeps.Request, error) {
	originalDir, err := os.Getwd()
	if err != nil {
		return scandeps.Request{}, fmt.Errorf("failed to get current directory: %w", err)
	}
	if err := os.Chdir(c.dir); err != nil {
		return scandeps.Request{}, fmt.Errorf("failed to change directory to %s: %w", c.dir, err)
	}
	defer os.Chdir(originalDir)

	buildNinjaPath := "build.ninja"
	execRoot := originalDir
	buildPath := build.NewPath(execRoot, ".")

	nstate, err := ninjabuild.Load(ctx, buildNinjaPath, buildPath)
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
	req := scandeps.Request{}

	fsys := os.DirFS(".")

	switch {
	case strings.Contains(compiler, "clang-cl"):
		params, err := msvcutil.ExtractScanDepsParams(ctx, cmdLine, nil, fsys)
		if err != nil {
			return scandeps.Request{}, fmt.Errorf("failed to extract msvc scandeps params for target %q: %w", c.targetName, err)
		}
		req.Sources = params.Sources
		req.Includes = params.Includes
		req.Dirs = params.Dirs
		req.QuoteDirs = params.QuoteDirs
		req.Frameworks = params.Frameworks
		req.Sysroots = params.Sysroots
		req.Defines = params.Defines
	case strings.Contains(compiler, "clang"), strings.Contains(compiler, "gcc"):
		params, err := gccutil.ExtractScanDepsParams(ctx, cmdLine, nil, fsys)
		if err != nil {
			return scandeps.Request{}, fmt.Errorf("failed to extract gcc scandeps params for target %q: %w", c.targetName, err)
		}
		req.Sources = params.Sources
		req.Includes = params.Includes
		req.Dirs = params.Dirs
		req.QuoteDirs = params.QuoteDirs
		req.Frameworks = params.Frameworks
		req.Sysroots = params.Sysroots
		req.Defines = params.Defines
	default:
		return scandeps.Request{}, fmt.Errorf("unsupported compiler %q for target %q", compiler, c.targetName)
	}

	return req, nil
}

func (c *Command) scanWithRequest(ctx context.Context, execRoot string, req scandeps.Request) error {
	fmt.Printf("request=%#v\n", req)
	inputDeps, err := loadInputDeps(filepath.Join(c.dir, c.stateDir))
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

func loadInputDeps(dir string) (map[string][]string, error) {
	buf, err := os.ReadFile(filepath.Join(dir, ".siso_config"))
	if err != nil {
		return nil, err
	}
	var stepConfig ninjabuild.StepConfig
	err = json.Unmarshal(buf, &stepConfig)
	if err != nil {
		return nil, fmt.Errorf("load %s/.siso_config: %w", dir, err)
	}
	inputDeps := stepConfig.InputDeps

	buf, err = os.ReadFile(filepath.Join(dir, ".siso_filegroups"))
	if err != nil {
		return nil, err
	}
	var filegroups buildconfig.Filegroups
	err = json.Unmarshal(buf, &filegroups)
	if err != nil {
		return nil, fmt.Errorf("load %s/.filegroups: %w", dir, err)
	}
	maps.Copy(inputDeps, filegroups.Filegroups)
	return inputDeps, nil
}
