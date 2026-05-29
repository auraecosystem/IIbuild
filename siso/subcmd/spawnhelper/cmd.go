// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package spawnhelper implements the hidden "spawn-helper" subcommand that Siso
// re-execs itself as, to fork+exec local build actions without forking the
// large-heap main process. See execute/localexec/spawnhelper for details.
package spawnhelper

import (
	"flag"

	"github.com/google/subcommands"
)

// Cmd returns the spawn-helper subcommand.
func Cmd() *Command {
	return &Command{}
}

// Command implements the spawn-helper subcommand.
type Command struct {
	socket  string
	deathFD int
}

func (*Command) Name() string { return "spawn-helper" }

func (*Command) Synopsis() string { return "internal: fork/exec server for local actions" }

func (*Command) Usage() string {
	return `internal helper that spawns local build actions on behalf of siso.

Users do not run this directly; siso launches it automatically for local
actions, to avoid fork()ing its large heap.
`
}

func (c *Command) SetFlags(f *flag.FlagSet) {
	f.StringVar(&c.socket, "socket", "", "unix socket path to listen on")
	f.IntVar(&c.deathFD, "death-fd", 0, "inherited fd to watch; exit when it reaches EOF (parent died)")
}

var _ subcommands.Command = (*Command)(nil)
