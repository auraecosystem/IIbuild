// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Binary sitc-bench drives the sitc end-to-end benchmark scenarios. It runs
// on a benchmark host against a kajiya backend and writes one results
// directory per run, ready for "sitc-bench report" comparisons.
package main

import (
	"fmt"
	"os"
)

func usage() {
	fmt.Fprintf(os.Stderr, `Usage:
  sitc-bench setup  [-config <path>]
  sitc-bench run    [-config <path>] -scenario s1|s2|s3|s4 [-count N]
  sitc-bench report <resultsDirA> <resultsDirB>

Config defaults to ~/sitc-bench/config.json.
`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "setup":
		err = runSetup(os.Args[2:])
	case "run":
		err = runScenario(os.Args[2:])
	case "report":
		err = runReport(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "sitc-bench %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}
