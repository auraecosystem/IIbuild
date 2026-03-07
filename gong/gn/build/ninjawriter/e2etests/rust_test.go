// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"testing"
)

func TestRust_Executable(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("rust_bin") { command = "rustc" }
}

executable("app") {
  crate_root = "main.rs"
}`,
			"main.rs": "",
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
rule rust_bin
  command = rustc

subninja obj/app.ninja
`,
			"obj/app.ninja": `
output_dir = obj
target_output_name = app
target_out_dir = obj

build obj/app: rust_bin ../../main.rs
  crate_name = app
  crate_type = bin
  externs =
  rustdeps =
  rustflags =
`,
		},
	)
}
func TestRust_DepOnStaticLibrary(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("cxx") { command = "clang++" }
  tool("alink") { command = "ar" }
  tool("rust_bin") { command = "rustc" }
}

static_library("cpp_lib") {
  sources = [ "cpp/hello.cpp" ]
}

executable("rust_bin") {
  crate_root = "rust/main.rs"
  deps = [ ":cpp_lib" ]
}`,
		},
		map[string]string{
			"obj/cpp_lib.ninja": `
output_extension = .a
output_dir = obj
target_output_name = libcpp_lib
target_out_dir = obj

build obj/libcpp_lib.hello.cpp.o: cxx ../../cpp/hello.cpp
  source_file_part =
  source_name_part =
build obj/libcpp_lib.a: alink obj/libcpp_lib.hello.cpp.o
  arflags =
`,
			"obj/rust_bin.ninja": `
output_dir = obj
target_output_name = rust_bin
target_out_dir = obj

build obj/rust_bin: rust_bin ../../rust/main.rs | obj/libcpp_lib.a
  crate_name = rust_bin
  crate_type = bin
  externs =
  rustdeps = -Clink-arg=obj/libcpp_lib.a
  rustflags =
`,
		},
	)
}

func TestRust_AliasedDeps(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("rust_rlib") { command = "rustc" }
}

rust_library("bar") {
  crate_root = "bar.rs"
}

rust_library("foo") {
  crate_root = "foo.rs"
  deps = [ ":bar" ]
  aliased_deps = {
    bar_aliased = ":bar"
  }
}`,
			"foo.rs": "",
			"bar.rs": "",
		},
		map[string]string{
			"obj/foo.ninja": `
output_extension = .rlib
output_dir = obj
target_output_name = libfoo
target_out_dir = obj

build obj/libfoo.rlib: rust_rlib ../../foo.rs | obj/libbar.rlib
  crate_name = foo
  crate_type = rlib
  externs = --extern bar_aliased=obj/libbar.rlib
  rustdeps =
  rustflags =
`,
		},
	)
}

func TestRust_OutputNameOverride(t *testing.T) {
	runTest(t,
		map[string]string{
			"build/BUILDCONFIG.gn": `
set_default_toolchain("//:tc")`,
			"BUILD.gn": `
toolchain("tc") {
  tool("rust_rlib") { command = "rustc" }
}

rust_library("bar") {
  crate_root = "bar.rs"
  crate_name = "bar_crate"
  output_name = "bar1"
}

rust_library("bar2") {
  crate_root = "bar.rs"
  crate_name = "bar_crate"
  output_name = "bar2"
}`,
			"bar.rs": "",
		},
		map[string]string{
			"obj/bar.ninja": `
output_extension = .rlib
output_dir = obj
target_output_name = bar1
target_out_dir = obj

build obj/libbar1.rlib: rust_rlib ../../bar.rs
  crate_name = bar_crate
  crate_type = rlib
  externs =
  rustdeps =
  rustflags =
`,
			"obj/bar2.ninja": `
output_extension = .rlib
output_dir = obj
target_output_name = bar2
target_out_dir = obj

build obj/libbar2.rlib: rust_rlib ../../bar.rs
  crate_name = bar_crate
  crate_type = rlib
  externs =
  rustdeps =
  rustflags =
`,
		},
	)
}
