package e2etests

import (
	"testing"
)

func TestNestedTemplateTarget(t *testing.T) {
	files := map[string]string{
		"build/BUILDCONFIG.gn": `
set_default_toolchain("//:default")

template("component") {
  target("source_set", target_name) {
    forward_variables_from(invoker, "*")
  }
}
`,
		"BUILD.gn": `
toolchain("default") {
  tool("stamp") {
    command = "touch {{output}}"
    description = "STAMP {{output}}"
  }
}

template("mojom") {
  target("component", target_name) {
    forward_variables_from(invoker, "*")
  }
}

mojom("my_mojom") {
  sources = [ "foo.mojom" ]
}

group("gn_all") {
  deps = [ ":my_mojom" ]
}
`,
	}

	wantNinja := map[string]string{
		"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
build my_mojom: phony
build gn_all: phony
build $:my_mojom: phony
build $:gn_all: phony

build all: phony

default all
`,
	}

	runTest(t, files, wantNinja)
}

func TestComplexNestedTemplateTarget(t *testing.T) {
	files := map[string]string{
		"build/BUILDCONFIG.gn": `
set_default_toolchain("//:default")
import("//build/component.gni")
`,
		"build/component.gni": `
template("component") {
  target("source_set", target_name) {
    forward_variables_from(invoker, "*")
  }
}
`,
		"mojo/mojom.gni": `
import("//build/component.gni")
template("mojom") {
  target("component", target_name) {
    forward_variables_from(invoker, "*")
  }
}
`,
		"BUILD.gn": `
toolchain("default") {
  tool("stamp") {
    command = "touch {{output}}"
    description = "STAMP {{output}}"
  }
}

import("//mojo/mojom.gni")

mojom("my_mojom") {
  sources = [ "foo.mojom" ]
}

group("gn_all") {
  deps = [ ":my_mojom" ]
}
`,
	}

	wantNinja := map[string]string{
		"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
build my_mojom: phony
build gn_all: phony
build $:my_mojom: phony
build $:gn_all: phony

build all: phony

default all
`,
	}

	runTest(t, files, wantNinja)
}

func TestExoticFeaturesTarget(t *testing.T) {
	files := map[string]string{
		"build/BUILDCONFIG.gn": `
set_default_toolchain("//:default")

is_mac = true
if (is_mac) {
  import("//build/mac_defaults.gni")
} else {
  import("//build/generic_defaults.gni")
}

set_defaults("source_set") {
  configs = [ "//:default_configs" ]
}

template("my_component") {
  target("source_set", target_name) {
    forward_variables_from(invoker, "*")
    if (!defined(deps)) {
      deps = []
    }
    deps += [ ":base_dep" ]
  }
}

set_defaults("my_component") {
  testonly = true
}
`,
		"build/mac_defaults.gni": `
use_mac_sdk = true
`,
		"build/generic_defaults.gni": `
use_mac_sdk = false
`,
		"BUILD.gn": `
toolchain("default") {
  tool("stamp") {
    command = "touch {{output}}"
    description = "STAMP {{output}}"
  }
}

config("default_configs") {
}

group("base_dep") {
}

my_component("foo") {
  sources = [ "foo.cc" ]
}

group("gn_all") {
  deps = [ ":foo" ]
}
`,
	}

	// We'll verify that "foo" is generated and includes the defaults.
	// For now, we'll just check if it generates at all.
	wantNinja := map[string]string{
		"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
build base_dep: phony
build foo: phony
build gn_all: phony
build $:base_dep: phony
build $:foo: phony
build $:gn_all: phony

build all: phony

default all
`,
	}

	runTest(t, files, wantNinja)
}
