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

build phony/foo: phony gen/a.out gen/b.out
`,
		},
	)
}
