// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Siso is a Ninja-compatible build system optimized for remote execution.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"syscall"

	log "github.com/golang/glog"
	"github.com/google/subcommands"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/hashfs/osfs"
	"go.chromium.org/build/siso/rcfile"
	"go.chromium.org/build/siso/subcmd/auth"
	"go.chromium.org/build/siso/subcmd/collector"
	"go.chromium.org/build/siso/subcmd/fetch"
	"go.chromium.org/build/siso/subcmd/fscmd"
	"go.chromium.org/build/siso/subcmd/isolate"
	"go.chromium.org/build/siso/subcmd/metricscmd"
	"go.chromium.org/build/siso/subcmd/ninja"
	"go.chromium.org/build/siso/subcmd/ninjafrontend"
	"go.chromium.org/build/siso/subcmd/proxy"
	"go.chromium.org/build/siso/subcmd/ps"
	"go.chromium.org/build/siso/subcmd/query"
	"go.chromium.org/build/siso/subcmd/recall"
	"go.chromium.org/build/siso/subcmd/report"
	"go.chromium.org/build/siso/subcmd/sandbox"
	"go.chromium.org/build/siso/subcmd/scandeps"
	"go.chromium.org/build/siso/subcmd/version"
	"go.chromium.org/build/siso/subcmd/webui"
	"go.chromium.org/build/siso/ui"
	"go.chromium.org/build/siso/workspace"

	_ "net/http/pprof" // import to let pprof register its HTTP handlers
)

var (
	pprofAddr     string
	cpuprofile    string
	memprofile    string
	mutexprofile  string
	blockprofile  string
	blockprofRate int
	mutexprofFrac int
	traceFile     string
)

const versionID = "v1.5.8"
const versionStr = "siso " + versionID

func main() {
	// Wraps sisoMain() because os.Exit() doesn't wait defers.
	os.Exit(sisoMain(context.Background()))
}

func sisoMain(ctx context.Context) int {
	flag.CommandLine.Usage = func() {
		w := flag.CommandLine.Output()
		fmt.Fprint(w, `
Usage: siso [flags] [command] [arguments]

e.g.
 $ siso ninja -C out/Default

`)
		fmt.Fprintf(w, "important flags of %s:\n", os.Args[0])

		f := flag.Lookup("credential_helper")
		fmt.Fprintf(w, `  -credential_helper path
    %s
    (default %q)
`, f.Usage, f.DefValue)
		f = flag.Lookup("version")
		fmt.Fprintf(w, `  -version
   %s
`, f.Usage)
		fmt.Fprintf(flag.CommandLine.Output(), `
Use "siso help" to display commands.
Use "siso help [command]" for more information about a command.
Use "siso flags" to display all flags.
`)
	}

	flag.StringVar(&pprofAddr, "pprof_addr", "", `listen address for "go tool pprof". e.g. "localhost:6060"`)
	flag.StringVar(&cpuprofile, "cpuprofile", "", "write cpu profile to this file")
	flag.StringVar(&memprofile, "memprofile", "", "write memory profile to this file")
	flag.StringVar(&mutexprofile, "mutexprofile", "", "write mutex profile to this file")
	flag.StringVar(&blockprofile, "blockprofile", "", "write block profile to this file")
	flag.IntVar(&blockprofRate, "blockprof_rate", 0, "block profile rate")
	flag.IntVar(&mutexprofFrac, "mutexprof_frac", 0, "mutex profile fraction")
	flag.StringVar(&traceFile, "trace", "", `go trace output for "go tool trace"`)

	credHelper := cred.DefaultCredentialHelper()
	flag.StringVar(&credHelper, "credential_helper", credHelper, `path to a credential helper.
    see https://github.com/EngFlow/credential-helper-spec/blob/main/spec.md
    "luci-auth" uses luci-auth.
    "gcloud" uses gcloud.
    "google-application-default" or "" uses Google Application Default Credentials.
    "mTLS" disables per RPC credentials.
    environment variable SISO_CREDENTIAL_HELPER sets default value.`)

	var printVersion bool
	flag.BoolVar(&printVersion, "version", false, "print version")

	// RC file control flags. Registered so flag.Parse() accepts them;
	// actual values are extracted by rcfile.PreScan before flag.Parse().
	flag.String("sisorc", "", "path to .sisorc file")
	flag.Bool("nosystem_rc", false, "skip system RC file (/etc/sisorc)")
	flag.Bool("nouser_rc", false, "skip user RC file (~/.sisorc)")
	flag.Bool("noproject_rc", false, "skip project RC file (<workspace>/.sisorc)")

	// Pre-scan args for RC control flags before flag.Parse().
	preScan := rcfile.PreScan(os.Args[1:], flag.CommandLine)

	// Convert relative --sisorc path to absolute before InitDir changes
	// the working directory, otherwise filepath.Abs in DiscoverFiles
	// would resolve it relative to the wrong directory.
	if preScan.SisoRCPath != "" && !filepath.IsAbs(preScan.SisoRCPath) {
		if abs, err := filepath.Abs(preScan.SisoRCPath); err == nil {
			preScan.SisoRCPath = abs
		}
	}

	// Resolve the workspace root and ninja directory. This is non-fatal
	// because some subcommands (auth, version, etc.) don't need it.
	// Note: -C and -config_repo_dir flags from .sisorc files are not
	// used here because workspace resolution must happen before RC
	// files can be discovered (the project RC lives in the workspace).
	if preScan.Dir == "" {
		preScan.Dir = "."
	}
	if d, err := workspace.InitDir(ctx, preScan.Dir, preScan.ConfigRepoDir); err == nil {
		ctx = workspace.NewContext(ctx, d)
		preScan.ConfigRepoDir = filepath.Join(d.WorkspaceRoot, d.ConfigRepoDir)
	}

	// Load RC files and inject startup args into os.Args.
	rcConfig, err := rcfile.Load(preScan)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error loading .sisorc: %v\n", err)
		return 1
	}
	if startupArgs := rcConfig.StartupArgs(); len(startupArgs) > 0 {
		newArgs := make([]string, 0, 1+len(startupArgs)+len(os.Args)-1)
		newArgs = append(newArgs, os.Args[0])
		newArgs = append(newArgs, startupArgs...)
		newArgs = append(newArgs, os.Args[1:]...)
		os.Args = newArgs
	}

	// set stderrthreshold to FATAL by default
	// but could be overridden by command line by flag.Parse later.
	if err := flag.Set("stderrthreshold", "FATAL"); err != nil {
		log.Exitf("failed to set --stderrthreshold=FATAL: %v\n", err)
	}
	flag.Parse()

	// Flush the log on exit to not lose any messages.
	defer log.Flush()

	// Print a stack trace when a panic occurs.
	defer func() {
		if r := recover(); r != nil {
			const size = 64 << 10
			buf := make([]byte, size)
			buf = buf[:runtime.Stack(buf, false)]
			log.Fatalf("panic: %v\n%s", r, buf)
		}
	}()

	if printVersion {
		return int(version.Cmd(versionStr).Execute(ctx, flag.CommandLine))
	}
	if blockprofile != "" && blockprofRate == 0 {
		blockprofRate = 1
	}
	if mutexprofile != "" && mutexprofFrac == 0 {
		mutexprofFrac = 1
	}
	if blockprofRate > 0 {
		runtime.SetBlockProfileRate(blockprofRate)
	}
	if mutexprofFrac > 0 {
		runtime.SetMutexProfileFraction(mutexprofFrac)
	}

	// Start an HTTP server that can be used to profile Siso during runtime.
	if pprofAddr != "" {
		// https://pkg.go.dev/net/http/pprof
		fmt.Fprintf(os.Stderr, "pprof is enabled, listening at http://%s/debug/pprof/\n", pprofAddr)
		go func() {
			log.Infof("pprof http listener: %v", http.ListenAndServe(pprofAddr, nil))
		}()
		defer func() {
			fmt.Fprintf(os.Stderr, "pprof is still listening at http://%s/debug/pprof/\n", pprofAddr)
			fmt.Fprintln(os.Stderr, "Press Ctrl-C to terminate the process")
			sigch := make(chan os.Signal, 1)
			signal.Notify(sigch, os.Interrupt, syscall.SIGTERM)
			<-sigch
		}()
	}

	// Save a CPU profile to disk on exit.
	if cpuprofile != "" {
		f, err := os.Create(cpuprofile)
		if err != nil {
			log.Fatalf("failed to create cpuprofile file: %v", err)
		}
		err = pprof.StartCPUProfile(f)
		if err != nil {
			log.Errorf("failed to start CPU profiler: %v", err)
		}
		defer pprof.StopCPUProfile()
	}

	// Save a heap profile to disk on exit.
	if memprofile != "" {
		f, err := os.Create(memprofile)
		if err != nil {
			log.Fatalf("failed to create memprofile file: %v", err)
		}
		defer func() {
			err := pprof.WriteHeapProfile(f)
			if err != nil {
				log.Errorf("failed to write heap profile: %v", err)
			}
		}()
	}

	// Save a mutex profile to disk on exit.
	if mutexprofile != "" {
		f, err := os.Create(mutexprofile)
		if err != nil {
			log.Fatalf("failed to create mutexprofile file: %v", err)
		}
		defer func() {
			if err := pprof.Lookup("mutex").WriteTo(f, 0); err != nil {
				log.Errorf("failed to write mutex profile: %v", err)
			}
			if err := f.Close(); err != nil {
				log.Errorf("failed to close mutexprofile file: %v", err)
			}
		}()
	}

	// Save a block profile to disk on exit.
	if blockprofile != "" {
		f, err := os.Create(blockprofile)
		if err != nil {
			log.Fatalf("failed to create blockprofile file: %v", err)
		}
		defer func() {
			if err := pprof.Lookup("block").WriteTo(f, 0); err != nil {
				log.Errorf("failed to write block profile: %v", err)
			}
			if err := f.Close(); err != nil {
				log.Errorf("failed to close blockprofile file: %v", err)
			}
		}()
	}

	// Save a go trace to disk during execution.
	if traceFile != "" {
		fmt.Fprintf(os.Stderr, "enable go trace in %q\n", traceFile)
		f, err := os.Create(traceFile)
		if err != nil {
			log.Fatalf("Failed to create go trace output file: %v", err)
		}
		defer func() {
			fmt.Fprintf(os.Stderr, "go trace: go tool trace %s\n", traceFile)
			cerr := f.Close()
			if cerr != nil {
				log.Fatalf("Failed to close go trace output file: %v", cerr)
			}
		}()
		if err := trace.Start(f); err != nil {
			log.Fatalf("Failed to start go trace: %v", err)
		}
		defer trace.Stop()
	}

	// Initialize the UI and ensure we restore the state of the terminal upon exit.
	ui.Init()
	defer ui.Restore()

	authOpts := cred.AuthOpts(credHelper)
	subcommands.Register(ninja.Cmd(authOpts, versionID), "")

	subcommands.Register(recall.Cmd(authOpts), "reapi")
	subcommands.Register(fetch.Cmd(authOpts), "reapi")
	subcommands.Register(isolate.Cmd(authOpts), "reapi")
	subcommands.Register(proxy.Cmd(authOpts), "reapi")

	subcommands.Register(fscmd.Cmd(authOpts), "investigation")
	subcommands.Register(metricscmd.Cmd(), "investigation")
	subcommands.Register(ps.Cmd(), "investigation")
	subcommands.Register(query.Cmd(), "investigation")
	subcommands.Register(report.Cmd(), "investigation")
	subcommands.Register(webui.Cmd(versionID), "investigation")

	subcommands.Register(auth.CheckCmd(authOpts), "auth")
	subcommands.Register(auth.LoginCmd(authOpts), "auth")
	subcommands.Register(auth.LogoutCmd(authOpts), "auth")

	subcommands.Register(ninjafrontend.Cmd(), "debugging")
	subcommands.Register(sandbox.Cmd(), "debugging")
	subcommands.Register(scandeps.Cmd(), "debugging")

	subcommands.Register(collector.Cmd(authOpts, versionID), "internal-helper")
	subcommands.Register(osfs.HelperCmd(), "internal-helper")

	subcommands.Register(subcommands.FlagsCommand(), "command-help")
	subcommands.Register(subcommands.HelpCommand(), "command-help")
	subcommands.Register(version.Cmd(versionStr), "command-help")

	return int(executeWithRC(ctx, rcConfig))
}

// executeWithRC replicates the behavior of subcommands.Execute but injects
// RC file arguments between flag registration (SetFlags) and parsing (Parse).
// This allows .sisorc entries to be overridden by command-line flags.
func executeWithRC(ctx context.Context, rcConfig *rcfile.Config) subcommands.ExitStatus {
	if flag.NArg() < 1 {
		flag.Usage()
		return subcommands.ExitUsageError
	}

	name := flag.Arg(0)

	var subCmd subcommands.Command
	subcommands.DefaultCommander.VisitCommands(func(_ *subcommands.CommandGroup, cmd subcommands.Command) {
		if cmd.Name() == name {
			subCmd = cmd
		}
	})
	if subCmd == nil {
		flag.Usage()
		return subcommands.ExitUsageError
	}

	flagSet := flag.NewFlagSet(name, flag.ContinueOnError)
	flagSet.Usage = func() {
		subcommands.DefaultCommander.ExplainCommand(os.Stderr, subCmd)
	}

	// Register -C and -config_repo_dir so flag.Parse accepts them
	// without erroring on unknown flags. The values are unused here;
	// workspace resolution already happened in sisoMain via InitDir.
	var dirFlag workspace.DirFlag
	dirFlag.RegisterFlags(flagSet)
	subCmd.SetFlags(flagSet)

	// Prepend RC file args before CLI args so CLI flags override via last-wins.
	rcArgs, err := rcConfig.CommandArgs(name, flagSet)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error in .sisorc: %v\n", err)
		return subcommands.ExitUsageError
	}
	cliArgs := flag.Args()[1:]
	allArgs := make([]string, 0, len(rcArgs)+len(cliArgs))
	allArgs = append(allArgs, rcArgs...)
	allArgs = append(allArgs, cliArgs...)

	if flagSet.Parse(allArgs) != nil {
		return subcommands.ExitUsageError
	}

	return subCmd.Execute(ctx, flagSet)
}
