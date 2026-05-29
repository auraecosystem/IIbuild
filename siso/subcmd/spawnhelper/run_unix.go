// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package spawnhelper

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/subcommands"

	"go.chromium.org/build/siso/execute/localexec/spawnhelper"
)

func (c *Command) Execute(ctx context.Context, _ *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	if c.socket == "" {
		fmt.Fprintln(os.Stderr, "spawn-helper: -socket is required")
		return subcommands.ExitUsageError
	}
	lis, err := spawnhelper.Listen(c.socket)
	if err != nil {
		fmt.Fprintf(os.Stderr, "spawn-helper: listen %q: %v\n", c.socket, err)
		return subcommands.ExitFailure
	}
	defer lis.Close()
	// Exit (cleaning up our socket dir) as soon as the parent siso process dies,
	// so the helper never outlives the build it serves.
	if c.deathFD > 0 {
		go func() {
			spawnhelper.WatchParentDeath(c.deathFD)
			_ = os.RemoveAll(filepath.Dir(c.socket))
			os.Exit(0)
		}()
	}
	if err := spawnhelper.Serve(ctx, lis); err != nil {
		fmt.Fprintf(os.Stderr, "spawn-helper: serve: %v\n", err)
		return subcommands.ExitFailure
	}
	return subcommands.ExitSuccess
}
