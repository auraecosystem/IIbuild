// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import "testing"

func TestCopySchema(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("copy") { command = "cp {{source}} {{output}}" }
  tool("stamp") { command = "touch {{output}}" }
}

copy("my_copy") {
  sources = [ "a.txt", "b.txt" ]
  outputs = [ "$target_out_dir/{{source_file_part}}" ]
}

action("use_copy") {
  script = "foo.py"
  sources = get_target_outputs(":my_copy")
  outputs = [ "$target_out_dir/done.txt" ]
  args = [ "--done" ]
}
`,
		},
		map[string]string{
			"toolchain.ninja": `
rule copy
  command = cp ${in} ${out}

rule stamp
  command = touch ${out}

subninja gen/my_copy.ninja
rule ___use_copy____tc__rule
  command = /path/to/my/python ../../foo.py --done
  description = ACTION //:use_copy(//:tc)
  restat = 1

build obj/done.txt: ___use_copy____tc__rule | ../../foo.py obj/a.txt obj/b.txt
build phony/use_copy: phony obj/done.txt
`,
			"gen/my_copy.ninja": `
output_extension = .txt
output_dir = gen
target_output_name = b
target_out_dir = gen

build obj/a.txt: copy ../../a.txt
build obj/b.txt: copy ../../b.txt
`,
		},
	)
}

func TestGeneratedFileSchema(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("stamp") { command = "touch {{output}}" }
}

generated_file("my_gen") {
  outputs = [ "$target_out_dir/gen.txt" ]
  contents = "Hello World"
}

action("use_gen") {
  script = "foo.py"
  sources = get_target_outputs(":my_gen")
  outputs = [ "$target_out_dir/done.txt" ]
  args = [ "--done" ]
}
`,
		},
		map[string]string{
			"toolchain.ninja": `
rule stamp
  command = touch ${out}

build phony/my_gen: phony obj/gen.txt
rule ___use_gen____tc__rule
  command = /path/to/my/python ../../foo.py --done
  description = ACTION //:use_gen(//:tc)
  restat = 1

build obj/done.txt: ___use_gen____tc__rule | ../../foo.py obj/gen.txt
build phony/use_gen: phony obj/done.txt
`,
		},
	)
}

func TestBundleDataSchema(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("stamp") { command = "touch {{output}}" }
}

bundle_data("my_bundle") {
  sources = [ "rsc/img.png", "rsc/icon.ico" ]
  outputs = [ "$target_out_dir/{{source_file_part}}" ]
}

action("use_bundle") {
  script = "foo.py"
  sources = get_target_outputs(":my_bundle")
  outputs = [ "$target_out_dir/done.txt" ]
  args = [ "--done" ]
}
`,
		},
		map[string]string{
			"toolchain.ninja": `
rule stamp
  command = touch ${out}

build phony/my_bundle: phony obj/img.png obj/icon.ico
rule ___use_bundle____tc__rule
  command = /path/to/my/python ../../foo.py --done
  description = ACTION //:use_bundle(//:tc)
  restat = 1

build obj/done.txt: ___use_bundle____tc__rule | ../../foo.py obj/img.png obj/icon.ico
build phony/use_bundle: phony obj/done.txt
`,
		},
	)
}
