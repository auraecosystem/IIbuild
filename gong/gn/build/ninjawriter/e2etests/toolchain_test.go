// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import "testing"

func TestToolchain_MultiToolchainOutDir(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:default")`,
			"BUILD.gn": `
toolchain("default") {
  tool("stamp") { command = "touch {{output}}" }
}

toolchain("host") {
  tool("stamp") { command = "touch {{output}}" }
}

action("foo") {
  script = "foo.py"
  outputs = [ "$target_gen_dir/foo.out" ]
  deps = [ ":bar(//:host)" ]
}

action("bar") {
  script = "bar.py"
  outputs = [ "$target_gen_dir/bar.out" ]
}
`,
		},
		map[string]string{
			"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
subninja host/toolchain.ninja
build bar: phony gen/bar.out
build $:bar: phony gen/bar.out

build all: phony $
    gen/bar.out

default all
`,
			"toolchain.ninja": `
rule stamp
  command = touch ${out}

rule ___bar____default__rule
  command = /path/to/my/python ../../bar.py
  description = ACTION //:bar(//:default)
  restat = 1

build gen/bar.out: ___bar____default__rule | ../../bar.py
build phony/bar: phony gen/bar.out
`,
			"host/toolchain.ninja": `
rule stamp
  command = touch ${out}

`,
		},
	)
}

func TestToolchain_Args(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:default")
declare_args() {
  is_64bit = true
}
`,
			"BUILD.gn": `
toolchain("default") {
  tool("stamp") { command = "touch {{output}}" }
}

toolchain("host") {
  tool("stamp") { command = "touch {{output}}" }
  toolchain_args = {
    is_64bit = false
  }
}

action("check_args") {
  script = "check.py"
  outputs = [ "$target_gen_dir/out.txt" ]
  args = [ "--is_64bit", "$is_64bit" ]
}

action("check_args_host") {
  script = "check.py"
  outputs = [ "$target_gen_dir/out_host.txt" ]
  args = [ "--is_64bit", "$is_64bit" ]
}

group("all") {
  deps = [
    ":check_args",
    ":check_args_host(//:host)",
  ]
}
`,
		},
		map[string]string{
			"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
subninja host/toolchain.ninja
build check_args: phony gen/out.txt
build check_args_host: phony gen/out_host.txt
build $:check_args: phony gen/out.txt
build $:check_args_host: phony gen/out_host.txt

build all: phony $
    gen/out.txt $
    gen/out_host.txt

default all
`,
			"toolchain.ninja": `
rule stamp
  command = touch ${out}

rule ___check_args____default__rule
  command = /path/to/my/python ../../check.py --is_64bit true
  description = ACTION //:check_args(//:default)
  restat = 1

build gen/out.txt: ___check_args____default__rule | ../../check.py
build phony/check_args: phony gen/out.txt
rule ___check_args_host____default__rule
  command = /path/to/my/python ../../check.py --is_64bit true
  description = ACTION //:check_args_host(//:default)
  restat = 1

build gen/out_host.txt: ___check_args_host____default__rule | ../../check.py
build phony/check_args_host: phony gen/out_host.txt
`,
			"host/toolchain.ninja": `
rule stamp
  command = touch ${out}

`,
		},
	)
}
