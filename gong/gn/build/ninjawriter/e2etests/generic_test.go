// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"testing"
)

func TestGeneric_Group(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("stamp") { command = "touch" }
}

group("foo") {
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

func TestGeneric_Action(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("stamp") { command = "touch" }
}

action("foo") {
  script = "foo.py"
  outputs = [ "//out/Default/obj/foo.out" ]
  args = [ "--out", "foo.out" ]
}`,
		},
		map[string]string{
			"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
` +
				// TODO: need to fix the //out/Default/ part of this.
				`build foo: phony //out/Default/obj/foo.out
build $:foo: phony //out/Default/obj/foo.out

build all: phony $
    //out/Default/obj/foo.out

default all
`,
			"toolchain.ninja": `
rule stamp
  command = touch

subninja obj/foo.ninja
`,
			"obj/foo.ninja": `
output_extension = .out
output_dir = obj
target_output_name = foo
target_out_dir = obj

rule _____foo____tc____rule
  command = python3 ../../foo.py --out foo.out
  description = ACTION //:foo(//:tc)
  restat = 1
` +
				// TODO: need to fix the //out/Default/ part of this.
				`build //out/Default/obj/foo.out: _____foo____tc____rule | ../../foo.py
`,
		},
	)
}
