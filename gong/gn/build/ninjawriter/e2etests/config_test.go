// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import "testing"

func TestConfig_Propagation(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")
set_defaults("action") {
  args = [ "--default-arg" ]
}
`,
			"BUILD.gn": `
toolchain("tc") {
  tool("stamp") { command = "touch {{output}}" }
}

action("foo") {
  script = "foo.py"
  outputs = [ "$target_gen_dir/foo.out" ]
  # args should inherit "--default-arg" from set_defaults and append "--foo-arg"
  args += [ "--foo-arg" ]
}

group("gn_all") {
  deps = [ ":foo" ]
}
`,
		},
		map[string]string{
			"toolchain.ninja": `
rule stamp
  command = touch ${out}

rule ___foo____tc__rule
  command = /path/to/my/python ../../foo.py --default-arg --foo-arg
  description = ACTION //:foo(//:tc)
  restat = 1

build gen/foo.out: ___foo____tc__rule | ../../foo.py
build phony/foo: phony gen/foo.out
build phony/gn_all: phony gen/foo.out
`,
		},
	)
}

func TestConfig_PublicDepsPropagation(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")
`,
			"BUILD.gn": `
toolchain("tc") {
  tool("stamp") { command = "touch {{output}}" }
}

action("a") {
  script = "a.py"
  outputs = [ "$target_gen_dir/a.out" ]
}

group("b") {
  public_deps = [ ":a" ]
}

action("c") {
  script = "c.py"
  outputs = [ "$target_gen_dir/c.out" ]
  deps = [ ":b" ]
}

group("gn_all") {
  deps = [ ":c" ]
}
`,
		},
		map[string]string{
			"toolchain.ninja": `
rule stamp
  command = touch ${out}

rule ___a____tc__rule
  command = /path/to/my/python ../../a.py
  description = ACTION //:a(//:tc)
  restat = 1

build gen/a.out: ___a____tc__rule | ../../a.py
build phony/a: phony gen/a.out
build phony/b: phony 
rule ___c____tc__rule
  command = /path/to/my/python ../../c.py
  description = ACTION //:c(//:tc)
  restat = 1

build gen/c.out: ___c____tc__rule | ../../c.py
build phony/c: phony gen/c.out
build phony/gn_all: phony gen/c.out
`,
		},
	)
}
