// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package man

import (
	"bytes"
	"context"
	"flag"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/subcommands"
)

type dummyCmd struct {
	name       string
	synopsis   string
	usage      string
	flagVal    string
	avoidFlags bool
}

func (d *dummyCmd) Name() string     { return d.name }
func (d *dummyCmd) Synopsis() string { return d.synopsis }
func (d *dummyCmd) Usage() string    { return d.usage }
func (d *dummyCmd) SetFlags(f *flag.FlagSet) {
	if d.avoidFlags {
		return
	}
	f.StringVar(&d.flagVal, "dummy-flag", "default-val", "dummy - flag \\ usage")
}
func (d *dummyCmd) Execute(ctx context.Context, f *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	return subcommands.ExitSuccess
}

func TestGenerateMan(t *testing.T) {
	// Setup dummy global flags
	globalFlags := flag.NewFlagSet("global", flag.ContinueOnError)
	var dummyGlobal string
	globalFlags.StringVar(&dummyGlobal, "global-flag", "global-default", "global - flag \\ usage")

	// Setup commander and subcommands
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	cdr := subcommands.NewCommander(fs, "siso-test")

	cmd1 := &dummyCmd{
		name:     "foo",
		synopsis: "does foo - synopsis \\ escaping",
		usage:    ".leading dot\n'leading quote\nnormal line - flag \\ usage",
	}
	cmd2 := &dummyCmd{
		name:       "bar",
		synopsis:   "does bar",
		usage:      "bar usage string",
		avoidFlags: true,
	}

	cdr.Register(cmd1, "group1")
	cdr.Register(cmd2, "group2")

	var buf bytes.Buffer
	writeMan(&buf, cdr, globalFlags)

	got := buf.String()
	want := `.TH SISO 1 "" "Siso Manual"
.SH NAME
siso \- Siso is a Ninja-compatible build system optimized for remote execution.
.SH SYNOPSIS
.B siso
[\fIglobal flags\fR]
.I command
[\fIarguments\fR]
.SH DESCRIPTION
Siso is a build tool that aims to significantly speed up Chromium and Android builds.
It is designed as a drop\-in replacement for Ninja, allowing it to be used without requiring changes to developers' workflows.
.PP
Siso natively runs build actions on Remote Build Execution (RBE) and optimizes performance by avoiding stat, disk, and network I/O as much as possible.
It reduces resource consumption by sharing a single process memory space, and collects detailed performance metrics for build actions, enabling analysis via cloud tracing and profiling tools.
.SH GLOBAL FLAGS
.TP
\fB\-global\-flag\fR=\fIglobal\-default\fR
global \- flag \\ usage
.SH SUBCOMMANDS
.SS GROUP1
.TP
\fBfoo\fR \- does foo \- synopsis \\ escaping
.RS
.PP
\&.leading dot
\&'leading quote
normal line \- flag \\ usage
.PP
Flags:
.IP "\fB\-dummy\-flag\fR=\fIdefault\-val\fR" 4
dummy \- flag \\ usage
.RE
.SS GROUP2
.TP
\fBbar\fR \- does bar
.RS
.PP
bar usage string
.RE
`

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GenerateMan diff -want +got:\n%s", diff)
	}
}
