// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import "testing"

func TestActionForeach_Basic(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("stamp") { command = "touch" }
}

action_foreach("foo") {
  script = "foo.py"
  sources = [ "a.txt", "b.txt" ]
  outputs = [ "{{source_name_part}}.out" ]
  args = [ "--out", "{{source_name_part}}.out" ]
}`,
		},
		map[string]string{
			"toolchain.ninja": `
rule stamp
  command = touch

rule _____foo____tc____rule
  command = /path/to/my/python ../../foo.py ${foreach_args}
  description = ACTION //:foo(//:tc)
  restat = 1
build gen/a.out: _____foo____tc____rule ../../a.txt
  foreach_args = --out a.out
build gen/b.out: _____foo____tc____rule ../../b.txt
  foreach_args = --out b.out
build phony/foo: phony gen/a.out gen/b.out
`,
		},
	)
}
