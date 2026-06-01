// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package localexecserver implements the localexec-server subcommand.
//
// It is an internal helper started by siso to run local commands in a small,
// separate process. fork+exec from the main siso process is slow on macOS
// because fork cost scales with the parent's large VM/RSS; this tiny server
// forks cheaply. Users would not normally run this subcommand directly.
package localexecserver

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/google/subcommands"

	"go.chromium.org/build/siso/execute/localexec"
)

const usage = `run localexec server.

 $ siso localexec-server -addr <addr>

This is an internal helper started by siso; users would not run it directly.
`

// Cmd returns the Command for the `localexec-server` subcommand.
func Cmd() *Command {
	return &Command{}
}

// Command implements the localexec-server subcommand.
type Command struct {
	addr string
}

func (*Command) Name() string { return "localexec-server" }

func (*Command) Synopsis() string { return "run localexec server" }

func (*Command) Usage() string { return usage }

func (c *Command) SetFlags(flagSet *flag.FlagSet) {
	flagSet.StringVar(&c.addr, "addr", localexec.Addr, "address to listen on")
}

func (c *Command) Execute(ctx context.Context, flagSet *flag.FlagSet, _ ...any) subcommands.ExitStatus {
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
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, err := localexec.NewServer(ctx, c.addr)
	if err != nil {
		return err
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Run() }()

	select {
	case <-ctx.Done():
		srv.Stop()
		return nil
	case err := <-errCh:
		return err
	}
}
