// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"testing"
)

func TestTemplate_Group(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
template("my_group") {
  helper_name = "${target_name}_helper"
  group(helper_name) {
  }
  group(target_name) {
    deps = [ ":${helper_name}" ]
  }
}

my_group("foo") {
}

toolchain("tc") {
  tool("stamp") { command = "touch" }
}`,
		},
		map[string]string{
			"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
build foo_helper: phony
build foo: phony
build $:foo_helper: phony
build $:foo: phony

build all: phony

default all
`,
			"toolchain.ninja": `
rule stamp
  command = touch

build phony/foo_helper: phony ` +
				// TODO: fix missing dep on foo_helper?
				`
build phony/foo: phony ` + `
`,
		},
	)
}

func TestTemplate_OverrideBuiltin(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("cxx") { command = "clang++ -c {{source}} -o {{output}}" }
  tool("link") { command = "ld" }
}

template("executable") {
  executable(target_name) {
    sources = invoker.forward_sources
  }
}

executable("app") {
  forward_sources = [ "main.cc" ]
}`,
			"main.cc": "",
		},
		map[string]string{
			"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
build app: phony obj/app
build $:app: phony obj/app

build all: phony $
    obj/app

default all
`,
			"toolchain.ninja": `
rule cxx
  command = clang++ -c ${in} -o ${out}

rule link
  command = ld

subninja obj/app.ninja
`,
			"obj/app.ninja": `
output_dir = obj
target_output_name = app
target_out_dir = obj

build obj/app.main.cc.o: cxx ../../main.cc
  cflags =
  source_file_part =
  source_name_part =
build obj/app: link obj/app.main.cc.o
  frameworks =
  ldflags =
  libs =
  swiftmodules =
`,
		},
	)
}

func TestTemplate_LexicalClosure(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
# Test lexical variable closure (variables are snapshotted on definition)
snapshot_var = 1
template("snapshot") {
  assert(snapshot_var == 1)
  group(target_name) {}
}

snapshot_var = 2
not_snapshotted = 3

snapshot("foo") {
}

toolchain("tc") {
  tool("stamp") { command = "touch" }
}`,
		},
		map[string]string{
			"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
build foo: phony
build $:foo: phony

build all: phony

default all
`,
			"toolchain.ninja": `
rule stamp
  command = touch

build phony/foo: phony ` + `
`,
		},
	)
}
